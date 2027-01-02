package proxysidecar

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeJudge is a judge on loopback, in the shape of Strands Decider's
// /v1/systemone. It scores each question by a rule that a test sets, and keeps
// what it was asked and with which Authorization header.
type fakeJudge struct {
	srv   *httptest.Server
	calls atomic.Int64
	// score returns the score for a question's state. Nil is a fixed 0.1.
	score func(state string) float64
	// fail makes it answer with this status instead.
	fail atomic.Int64
	// delay is how long it waits before it answers, in nanoseconds.
	delay atomic.Int64

	mu    sync.Mutex
	asked []string
	auth  []string
}

func newFakeJudge(t *testing.T, score func(string) float64) *fakeJudge {
	t.Helper()
	j := &fakeJudge{score: score}
	j.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		j.calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var req struct {
			State     string                     `json:"state"`
			Questions map[string]json.RawMessage `json:"questions"`
		}
		if r.URL.Path != "/v1/systemone" || r.Method != http.MethodPost || json.Unmarshal(body, &req) != nil || len(req.Questions["allow"]) == 0 {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		j.mu.Lock()
		j.asked = append(j.asked, req.State)
		j.auth = append(j.auth, r.Header.Get("Authorization"))
		j.mu.Unlock()
		if d := time.Duration(j.delay.Load()); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
		if st := int(j.fail.Load()); st != 0 {
			w.WriteHeader(st)
			return
		}
		s := 0.1
		if j.score != nil {
			s = j.score(req.State)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"fake","answers":{"allow":{"type":"noul","noul":`+strconv.FormatFloat(s, 'f', -1, 64)+`}},"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(j.srv.Close)
	return j
}

func (j *fakeJudge) questions() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.asked...)
}

func (j *fakeJudge) auths() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.auth...)
}
