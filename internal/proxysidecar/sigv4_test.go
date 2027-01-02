package proxysidecar

// A small AWS Signature Version 4 signer and verifier, for the tests of aws_auth. It is written
// from the specification
// (https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html)
// and is checked against a published test vector, so that it is not only the same mistake on
// both sides. ccodolo has no AWS SDK in its go.mod, and the binary must not get one.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"
)

func sha256hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func sigV4Key(secret, date, region, service string) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), date)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	return hmacSHA256(k, "aws4_request")
}

// awsEscape is the URI encoding that SigV4 uses: everything but A-Z a-z 0-9 - _ . ~ is
// percent encoded.
func awsEscape(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			sb.WriteByte(c)
		} else {
			fmt.Fprintf(&sb, "%%%02X", c)
		}
	}
	return sb.String()
}

func canonicalQuery(raw string) string {
	vals, _ := url.ParseQuery(raw)
	var parts []string
	for k, vs := range vals {
		for _, v := range vs {
			parts = append(parts, awsEscape(k)+"="+awsEscape(v))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "&")
}

// sigV4Signature computes the signature of a request whose headers are h (with the host as
// host), for the signed header names, the payload hash, the date and the scope.
func sigV4Signature(method, host, escapedPath, rawQuery string, h http.Header, signed []string, payloadHash, amzDate, scope, secret string) string {
	var canon strings.Builder
	for _, n := range signed {
		v := host
		if n != "host" {
			v = strings.Join(strings.Fields(strings.Join(h.Values(n), ",")), " ")
		}
		canon.WriteString(n + ":" + v + "\n")
	}
	if escapedPath == "" {
		escapedPath = "/"
	}
	cr := strings.Join([]string{method, escapedPath, canonicalQuery(rawQuery), canon.String(), strings.Join(signed, ";"), payloadHash}, "\n")
	parts := strings.Split(scope, "/")
	sts := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256hex([]byte(cr))
	return hex.EncodeToString(hmacSHA256(sigV4Key(secret, parts[0], parts[1], parts[2]), sts))
}

// The published test vector "get-vanilla" of the AWS Signature Version 4 test suite.
func TestSigV4MatchesThePublishedVector(t *testing.T) {
	h := http.Header{}
	h.Set("X-Amz-Date", "20150830T123600Z")
	got := sigV4Signature("GET", "example.amazonaws.com", "/", "", h, []string{"host", "x-amz-date"}, sha256hex(nil),
		"20150830T123600Z", "20150830/us-east-1/service/aws4_request", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY")
	if want := "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"; got != want {
		t.Fatalf("signature %s, want %s", got, want)
	}
}

// signWith signs req, whose body is body, as an AWS SDK does: with key and secret, for the region
// and service, at time now, with the headers host, x-amz-content-sha256 and x-amz-date (and any
// other header of req that the caller lists in extra). It sets the headers.
func signWith(req *http.Request, body []byte, key, secret, region, service string, now time.Time, extra ...string) string {
	amzDate := now.UTC().Format("20060102T150405Z")
	date := now.UTC().Format("20060102")
	ph := sha256hex(body)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", ph)
	signed := append([]string{"host", "x-amz-content-sha256", "x-amz-date"}, extra...)
	sort.Strings(signed)
	scope := date + "/" + region + "/" + service + "/aws4_request"
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	sig := sigV4Signature(req.Method, host, req.URL.EscapedPath(), req.URL.RawQuery, req.Header, signed, ph, amzDate, scope, secret)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", key, scope, strings.Join(signed, ";"), sig))
	return sig
}

// verifySigV4 checks the signature of a request that a server received, against the real key ID
// and secret, the way AWS does: it takes the signed header names from the Authorization header,
// and the payload hash from x-amz-content-sha256 after checking it against the body.
func verifySigV4(r *http.Request, body []byte, key, secret string) error {
	auth := r.Header.Get("Authorization")
	rest, ok := strings.CutPrefix(auth, "AWS4-HMAC-SHA256 ")
	if !ok {
		return fmt.Errorf("no SigV4 Authorization header")
	}
	fields := map[string]string{}
	for _, f := range strings.Split(rest, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(f), "=")
		fields[k] = v
	}
	cred := strings.SplitN(fields["Credential"], "/", 2)
	if len(cred) != 2 || cred[0] != key {
		return fmt.Errorf("the key ID is not the real one")
	}
	ph := r.Header.Get("X-Amz-Content-Sha256")
	if ph != sha256hex(body) {
		return fmt.Errorf("x-amz-content-sha256 is not the hash of the body")
	}
	got := sigV4Signature(r.Method, r.Host, r.URL.EscapedPath(), r.URL.RawQuery, r.Header, strings.Split(fields["SignedHeaders"], ";"), ph, r.Header.Get("X-Amz-Date"), cred[1], secret)
	if got != fields["Signature"] {
		return fmt.Errorf("the signature does not match")
	}
	return nil
}
