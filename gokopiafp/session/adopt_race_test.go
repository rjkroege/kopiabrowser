package session

// prompts/168: a repo.open adopting the open session while repo.closeDomain
// closes it must answer a live handle (or a fresh session), never the handle
// the close just removed.

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestAdoptRacingCloseDomainNeverReturnsAClosedHandle(t *testing.T) {
	needFixture(t)

	m := NewManager()
	t.Cleanup(m.Close)

	dir := t.TempDir()
	h := openAt(t, m, dir, true)

	paused := make(chan struct{})
	release := make(chan struct{})

	var once sync.Once

	adoptPauseHook = func() {
		once.Do(func() {
			close(paused)
			<-release
		})
	}
	t.Cleanup(func() { adoptPauseHook = nil })

	adopted := make(chan []byte, 1)

	go func() {
		adopted <- m.Call(mustJSON(t, map[string]any{
			"op": "repo.open",
			"args": map[string]any{
				"configPath": testConfig, "password": testPassword,
				"source": testSource, "stateDir": dir, "readOnly": true,
			},
		}))
	}()

	<-paused

	closed := make(chan struct{})

	go func() {
		m.Call(mustJSON(t, map[string]any{"op": "repo.closeDomain", "args": map[string]any{"stateDir": dir}}))
		close(closed)
	}()

	// Give the close time to run as far as it can while the adopt is paused.
	select {
	case <-closed:
	case <-time.After(300 * time.Millisecond):
	}

	close(release)

	res := <-adopted
	<-closed

	var out struct {
		Result struct {
			Handle uint64 `json:"handle"`
		} `json:"result"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	if out.Error != nil {
		t.Fatalf("adopting repo.open failed: %s: %s", out.Error.Code, out.Error.Message)
	}

	if _, ok := m.session(out.Result.Handle); !ok {
		t.Fatalf("repo.open answered handle %d (the adopted one was %d), which is already closed: %s", out.Result.Handle, h, res)
	}

	if out.Result.Handle == h {
		t.Errorf("repo.open answered the handle %d that repo.closeDomain closed", h)
	}

	call(t, m, map[string]any{"op": "repo.close", "handle": out.Result.Handle})
}
