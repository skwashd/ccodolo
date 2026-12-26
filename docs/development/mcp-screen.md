# The MCP Configuration Screen and the Connector Lookup

The code behind `--mcps`, `--connectors` and the screen that
`--reconfigure` opens. What a user sees is in
[The MCP Configuration Screen](../mcp-servers.md#the-mcp-configuration-screen).

## Pure Rules, One Model

`--mcps`, `--connectors` and the MCP configuration screen (`cmd/extselect.go`, `cmd/extconfig.go`, `cmd/extscreens.go`, `cmd/connectorlookup.go`): the rules are pure functions (`projectList`, `setMCP`, `setConnectors`, `withGlobal`, `addServerTo`, `serverInput.build`, `extDiffLines`), and the screen is one bubbletea model, `extConfigModel`, written directly (no huh).

It holds plain data and gets its side effects as functions (`extScreenInput.Fetch`, `Reload`), so `extconfig_test.go` sends it key and window messages and reads its state, its result and its `View()` text, the way `internal/dashboard/model_test.go` does: no terminal, Docker or login.

The one place that starts a program is `runExtConfig` (output to stderr, because stdout may be redirected), and `extScreen` is the seam the flow and `runRoot` tests replace.

## Flags, Then the Screen

Flags first (`applyExtFlags`), then the screen, then `checkExt`; a run that changed neither key skips the check so existing files are not judged.

The screen shows only when no flag names a key: `--reconfigure` with any of `--agent`, `--tools`, `--mcps`, `--connectors` shows no screens, and a new project shows it only when none of `--tools`, `--mcps`, `--connectors` is given and stdin is a terminal (`isInteractive`, `agentToolTUI` and `toolTUI` are variables so tests fake a terminal).

## Global and Project Lists

A project list only adds to the global one, so `projectList` saves the wanted selection minus the global entries, leaves the key unset when the global list already gives it, saves `[]` for none (which also turns the global entries off), and refuses a selection that leaves a global entry out.

The screen never offers that: global entries are rows that cannot be ticked, and a global `mcp` (even `[]`) locks the limit box on.

`extConfigModel.build` writes a key only when the user changed what it depends on, so pressing enter on an unchanged screen keeps every key as the file had it (`false` stays `false`, `[]` stays `[]`); keep that when adding rows.

The model's maps are shared between copies of the value, which is safe because bubbletea hands the model on one way only; tests build a fresh screen per case.

## The Lookup

A new project has no login, so no fetch. For an existing project of an agent with connectors, `extFlow.showScreen` calls `prepareLookup` first, because the image build prints on the terminal and would garble the screen, and only the lookup (`lookupRun.run`: `docker.Lookup`, parse, `extensions.WriteConnectors`) runs behind the screen as a `tea.Cmd`, with its standard error collected in a buffer. `prepareLookup` also asks the engine for the CPU limit (`docker.CPULimit`), because that call can take seconds and the lookup must not make it behind the screen. The warning about an engine that cannot limit CPU comes from the launch only.

`backgroundLookup` cancels and waits for a lookup that is still running when the screen ends (esc, ctrl+c, or enter during a fetch), so no container is left behind. A failed build opens the screen with the failure line and no fetch.

`docker.Lookup` runs the image once: `run --rm -i`, no `-t`, no labels, no repository or `volumes` mounts, working directory `/tmp`, `CCODOLO_TMUX=0`, none of the launch's own limits (the managed Claude Code file would make `claude mcp list` follow it, and `--setting-sources ""` skips the settings files where `disableClaudeAiConnectors` is written).

The container name ends in `-lookup-<time>`; it still starts with `ccodolo-`, so the dashboard's name prefix fallback may list it for the second it runs.

`runLookup` writes each further request that `More` returns (once, and only when a line of output ends) and closes the input from the stdout copier once `Answered` is true, and the write goroutine ends when the pipe closes.

Only names, URLs without a query string and IDs are saved or printed; a failed run leaves the table as it was.

## Drawing Changes Need a Terminal

The screen cannot be driven in a pty here, so a change to its drawing needs a manual try in a terminal.
