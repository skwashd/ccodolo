#!/bin/sh
# ccodolo route lock: the entrypoint of the agent's container on Apple's runtime
# when [network] is on, and in no other image. It has two entry points, and one way
# to become coder, so the two cannot drift.
#
#   lock.sh --sidecar <ipv4>... [--tcp-ip <ipv4>...] [--low-ports]
#           [--forward-proxy <ipv4:port> --bind <ipv4:port=n>...]
#           --workdir <dir> -- <command>...
#       The entrypoint. See below.
#   lock.sh --as-coder --workdir <dir> -- <command>...
#       Every `container exec` into the container goes through this, as root. A
#       process that the runtime starts with exec is not a child of PID 1, so it
#       would keep the container's capabilities in its bounding set and have no
#       no_new_privs. This gives it the same drop as the agent has, and runs the
#       command in <dir>.
#
# Apple's --internal network always gives the Mac an address, and no option
# removes it. So the container starts as root, in /, with only NET_ADMIN, SETUID,
# SETGID and SETPCAP (and NET_BIND_SERVICE with --low-ports, for the forwarder
# alone). This script removes every route, adds one for each
# sidecar, turns IPv6 off, and then becomes coder with no capabilities and
# no_new_privs. Any step that fails ends the container: the agent never starts on
# a network that is not locked.
#
# What it runs as root takes its inputs from its arguments, which ccodolo builds
# and which come after the image name (or, for exec, after the script's own name),
# so nothing in [environment] can shadow them. Nothing is read from a variable.
# Every program has an absolute path, found with the fixed PATH below, and the
# ones that run as root run with an empty environment. The variables that change
# how a program loads are removed from this script's own environment first, and
# ccodolo also refuses them when it builds the container's arguments.
#
# --sidecar is the address of each sidecar that the agent may reach, and the lock
# needs at least one. --tcp-ip is each IP address of a tcp entry, added to lo.
# --low-ports is for a tcp entry on a port below 1024: the forwarder keeps
# NET_BIND_SERVICE, which the container was given for it, and nothing else does.
# /proc/sys is read only on Apple's runtime, so the sysctl that lets every user
# listen there cannot be written.
# --forward-proxy and --bind start the forwarder of the tcp entries, which is
# coder from its first instruction and holds the lifeline on 127.0.0.1:7000. The
# agent's `ccodolo-agent hold` connects to that address before it starts the
# agent, so the agent never starts before the forwarder listens, and the
# forwarder ends with the container. Nothing stays root after the command starts.
#
# The tests run a copy of this file with the next two lines replaced, which is the
# only way to change them: nothing at run time can.
# --- fixed at build time ---
TOOLPATH=/usr/sbin:/usr/bin:/sbin:/bin
PROC=/proc
# --- end ---

set -eu
set -f
# Space, tab and newline: the x keeps the newline from being trimmed.
IFS=$(printf ' \t\nx')
IFS=${IFS%x}

# Nothing that changes how a program starts reaches a program that this runs.
unset LD_PRELOAD LD_LIBRARY_PATH LD_AUDIT LD_BIND_NOW LD_DEBUG LD_ORIGIN_PATH LD_PROFILE \
    LD_SHOW_AUXV LD_DYNAMIC_WEAK GLIBC_TUNABLES GCONV_PATH LOCPATH NLSPATH HOSTALIASES \
    BASH_ENV ENV

# The agent's own PATH comes back for the command.
if [ "${PATH+set}" = set ]; then
    ORIG_PATH=$PATH
    HAVE_PATH=1
else
    ORIG_PATH=
    HAVE_PATH=0
fi
PATH=$TOOLPATH
export PATH

die() {
    printf 'ccodolo lock: %s\n' "$*" >&2
    exit 1
}

# is_ipv4 ADDRESS: four decimal numbers from 0 to 255 with no leading zero.
is_ipv4() {
    case $1 in
    "" | *[!0-9.]* | .* | *. | *..*) return 1 ;;
    esac
    _old=$IFS
    IFS=.
    # Splitting on the dots is the point. Globbing is off (set -f).
    # shellcheck disable=SC2086
    set -- $1
    IFS=$_old
    [ $# -eq 4 ] || return 1
    for _o in "$@"; do
        case $_o in
        0?*) return 1 ;;
        esac
        [ "${#_o}" -le 3 ] && [ "$_o" -le 255 ] || return 1
    done
    return 0
}

# is_hostport ADDRESS:PORT with the address as above and a port from 1 to 65535.
is_hostport() {
    case $1 in
    *:*) ;;
    *) return 1 ;;
    esac
    is_ipv4 "${1%:*}" || return 1
    case ${1##*:} in
    "" | *[!0-9]*) return 1 ;;
    esac
    [ "${1##*:}" -ge 1 ] && [ "${1##*:}" -le 65535 ]
}

mode=lock
if [ "${1:-}" = --as-coder ]; then
    mode='exec'
    shift
fi

sidecars=
tcpips=
binds=
fwdproxy=
workdir=
lowports=0
nsidecars=0

while [ $# -gt 0 ]; do
    case $1 in
    --sidecar)
        [ $# -ge 2 ] || die "--sidecar needs an address"
        is_ipv4 "$2" || die "--sidecar $2 is not an IPv4 address"
        sidecars="$sidecars $2"
        nsidecars=$((nsidecars + 1))
        shift 2
        ;;
    --tcp-ip)
        [ $# -ge 2 ] || die "--tcp-ip needs an address"
        is_ipv4 "$2" || die "--tcp-ip $2 is not an IPv4 address"
        tcpips="$tcpips $2"
        shift 2
        ;;
    --low-ports)
        lowports=1
        shift
        ;;
    --forward-proxy)
        [ $# -ge 2 ] || die "--forward-proxy needs an address and port"
        is_hostport "$2" || die "--forward-proxy $2 is not address:port"
        fwdproxy=$2
        shift 2
        ;;
    --bind)
        [ $# -ge 2 ] || die "--bind needs address:port=number"
        is_hostport "${2%=*}" || die "--bind $2 is not address:port=number"
        case ${2##*=} in
        "" | *[!0-9]*) die "--bind $2 is not address:port=number" ;;
        esac
        binds="$binds $2"
        shift 2
        ;;
    --workdir)
        [ $# -ge 2 ] || die "--workdir needs a directory"
        workdir=$2
        shift 2
        ;;
    --)
        shift
        break
        ;;
    *)
        die "unknown argument $1"
        ;;
    esac
done

if [ "$mode" = lock ]; then
    [ "$nsidecars" -ge 1 ] || die "no sidecar address was given, so there is nowhere for the agent to connect. Refusing to start"
    if [ -n "$binds" ] && [ -z "$fwdproxy" ]; then
        die "--bind needs --forward-proxy"
    fi
elif [ -n "$sidecars$tcpips$binds$fwdproxy" ] || [ "$lowports" -ne 0 ]; then
    die "--as-coder takes a directory and a command, and nothing else"
fi
case $workdir in
/*) ;;
*) die "--workdir must be an absolute path" ;;
esac
[ $# -ge 1 ] || die "no command was given"
case $1 in
/*) ;;
*) die "the command must be an absolute path" ;;
esac

# Every program, by an absolute path.
need() {
    _p=$(command -v "$1") || die "$1 was not found in $TOOLPATH"
    case $_p in
    /*) printf '%s' "$_p" ;;
    *) die "$1 is not a program" ;;
    esac
}
ENVBIN=$(need env)
SETPRIV=$(need setpriv)
SH=$(need sh)

# The one drop. The forwarder, the agent and every exec become coder this way:
# no capability in any set, and no way to gain one.
# drop_args KEEP: the arguments of setpriv. KEEP is empty, or what to add back to
# every set after all of it is taken away.
drop_args() {
    printf '%s' "--reuid coder --regid coder --init-groups --inh-caps=-all$1 --ambient-caps=-all$1 --bounding-set=-all$1 --no-new-privs"
}
DROP=$(drop_args "")

# The forwarder's drop is the same one, but for --low-ports: then it is coder with
# NET_BIND_SERVICE and nothing else, in every set, so it can listen on a port
# below 1024 and can gain nothing. The capability is ambient because coder is not
# root: a capability that is only permitted is lost when ccodolo-agent starts.
# The agent cannot take it from the forwarder: a process may only trace one
# whose capabilities it holds itself.
FWDDROP=$DROP
if [ "$lowports" -eq 1 ]; then
    FWDDROP=$(drop_args ",+net_bind_service")
fi

# become_coder COMMAND...: replaces this process with the command, as coder, in
# the directory of --workdir. It does not return.
become_coder() {
    HOME=/home/coder
    USER=coder
    LOGNAME=coder
    export HOME USER LOGNAME
    if [ "$HAVE_PATH" -eq 1 ]; then
        PATH=$ORIG_PATH
        export PATH
    else
        unset PATH
    fi
    # The single quotes are right: the inner sh expands $1 and $@, not this one.
    # shellcheck disable=SC2016,SC2086
    exec "$SETPRIV" $DROP -- "$SH" -c 'cd "$1" && shift && exec "$@"' sh "$workdir" "$@"
}

if [ "$mode" = exec ]; then
    become_coder "$@"
fi

IP=$(need ip)

# root runs one program with an empty environment and the fixed PATH.
root() {
    "$ENVBIN" -i "PATH=$TOOLPATH" "$@"
}

# 1. Every route goes, the one to the Mac with them.
root "$IP" -4 route flush table main || die "could not remove the routes"

# 2. One route for each sidecar, and no other.
for s in $sidecars; do
    root "$IP" -4 route add "$s/32" dev eth0 scope link || die "could not add the route to $s"
done

# 3. IPv6 off. Removing the addresses is not enough: a router advertisement puts
# them back. The sysctl is the first choice. Where it cannot be written, a rule
# that refuses every IPv6 lookup stands in.
if [ -e "$PROC/sys/net/ipv6" ]; then
    v6off=0
    if { printf 1 >"$PROC/sys/net/ipv6/conf/all/disable_ipv6"; } 2>/dev/null &&
        { printf 1 >"$PROC/sys/net/ipv6/conf/default/disable_ipv6"; } 2>/dev/null; then
        v=
        # read fails at the end of a file that has no newline, and keeps the text.
        read -r v <"$PROC/sys/net/ipv6/conf/all/disable_ipv6" || :
        [ "$v" = 1 ] && v6off=1
    fi
    if [ "$v6off" -ne 1 ]; then
        root "$IP" -6 rule add pref 1 unreachable || die "could not turn IPv6 off"
    fi
fi

# 4. Each IP address of a tcp entry, on lo. coder could not add one.
for a in $tcpips; do
    root "$IP" addr add "$a/32" dev lo || die "could not add $a to lo"
done
# Nothing is written for --low-ports: step 6 gives the forwarder what it needs.

# 5. The routes are the sidecars' and no others.
routes=$(root "$IP" -4 -o route show table main) || die "could not read the routes back"
count=0
_old=$IFS
IFS='
'
for line in $routes; do
    first=${line%% *}
    first=${first%/32}
    case " $sidecars " in
    *" $first "*) ;;
    *) die "the route table holds a route that is not to a sidecar: $line" ;;
    esac
    count=$((count + 1))
done
IFS=$_old
[ "$count" -eq "$nsidecars" ] || die "the route table holds $count routes and there are $nsidecars sidecars"

# 6. The forwarder of the tcp entries. The background job is setpriv, which is
# coder from its first instruction and has nothing: no subshell stays behind as
# root, and nothing is written after the drop. It listens on 127.0.0.1:7000 once
# every bind is up, and the agent's hold waits for that before the agent starts.
if [ -n "$binds" ]; then
    # shellcheck disable=SC2086
    "$SETPRIV" $FWDDROP -- /usr/local/bin/ccodolo-agent forward --proxy "$fwdproxy" \
        --lifeline 127.0.0.1:7000 --wait 30s $binds &
fi

# 7. coder, with nothing.
become_coder "$@"
