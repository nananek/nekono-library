package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/model"
)

func authPostRemote(e *testEnv, path, body, remote, xff string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rr := httptest.NewRecorder()
	e.srv.ServeHTTP(rr, req)
	return rr
}

func TestPasswordRateLimitSurvivesPasskeyVerifyFlood(t *testing.T) {
	e := newTestEnv(t)
	remote := "192.0.2.1:1234"
	for i := 0; i < 10; i++ {
		rr := authPostRemote(e, "/api/v1/auth/password/login", `{"username":"owner","password":"wrong"}`, remote, "")
		if rr.Code != 401 {
			t.Fatalf("password prep %d: status=%d body=%s", i, rr.Code, rr.Body.String())
		}
	}
	if rr := authPostRemote(e, "/api/v1/auth/password/login", `{"username":"owner","password":"wrong"}`, remote, ""); rr.Code != 429 {
		t.Fatalf("expected 429 before flood, got %d %s", rr.Code, rr.Body.String())
	}
	for i := 0; i < 4096; i++ {
		id := uuid.NewString()
		rr := authPostRemote(e, "/api/v1/auth/passkeys/login/verify?challenge_id="+id, `{}`, remote, "")
		if rr.Code == 429 {
			t.Fatalf("unknown challenge flood %d unexpectedly rate limited", i)
		}
	}
	if rr := authPostRemote(e, "/api/v1/auth/password/login", `{"username":"owner","password":"wrong"}`, remote, ""); rr.Code != 429 {
		t.Fatalf("password rate limit evicted by passkey flood: status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPasswordRateLimitSourceIPAndProxyHeaders(t *testing.T) {
	e := newTestEnv(t)
	for i := 0; i < 10; i++ {
		remote := fmt.Sprintf("192.0.2.10:%d", 10000+i)
		rr := authPostRemote(e, "/api/v1/auth/password/login", `{"username":"owner","password":"wrong"}`, remote, "")
		if rr.Code != 401 {
			t.Fatalf("tcp prep %d: status=%d body=%s", i, rr.Code, rr.Body.String())
		}
	}
	if rr := authPostRemote(e, "/api/v1/auth/password/login", `{"username":"owner","password":"secret"}`, "192.0.2.10:59999", ""); rr.Code != 429 {
		t.Fatalf("same IP on new port bypassed limit: status=%d body=%s", rr.Code, rr.Body.String())
	}

	e2 := newTestEnv(t)
	for i := 0; i < 10; i++ {
		rr := authPostRemote(e2, "/api/v1/auth/password/login", `{"username":"owner","password":"wrong"}`, "@", "192.0.2.10")
		if rr.Code != 401 {
			t.Fatalf("uds prep %d: status=%d body=%s", i, rr.Code, rr.Body.String())
		}
	}
	if rr := authPostRemote(e2, "/api/v1/auth/password/login", `{"username":"owner","password":"secret"}`, "@", "198.51.100.20"); rr.Code != 200 {
		t.Fatalf("proxy header client isolation failed: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rr := authPostRemote(e2, "/api/v1/auth/password/login", `{"username":"owner","password":"secret"}`, "@", "192.0.2.10"); rr.Code != 429 {
		t.Fatalf("same proxied client should remain limited: status=%d body=%s", rr.Code, rr.Body.String())
	}

	e3 := newTestEnv(t)
	for i := 0; i < 10; i++ {
		rr := authPostRemote(e3, "/api/v1/auth/password/login", `{"username":"owner","password":"wrong"}`, "192.0.2.30:1234", "198.51.100.99")
		if rr.Code != 401 {
			t.Fatalf("tcp spoof prep %d: status=%d body=%s", i, rr.Code, rr.Body.String())
		}
	}
	if rr := authPostRemote(e3, "/api/v1/auth/password/login", `{"username":"owner","password":"secret"}`, "192.0.2.30:54321", "203.0.113.99"); rr.Code != 429 {
		t.Fatalf("untrusted X-Forwarded-For changed TCP bucket: status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPasswordUsernameLengthRejectedAndMemoryBounded(t *testing.T) {
	e := newTestEnv(t)
	tooLong := strings.Repeat("x", 257)
	body := fmt.Sprintf(`{"username":"%s","password":"wrong"}`, tooLong)
	if rr := authPostRemote(e, "/api/v1/auth/password/login", body, "192.0.2.1:1234", ""); rr.Code != 400 {
		t.Fatalf("long username status=%d body=%s want 400", rr.Code, rr.Body.String())
	}

	const count = 48
	const size = 512 << 10
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	big := strings.Repeat("x", size)
	for i := 0; i < count; i++ {
		payload := fmt.Sprintf(`{"username":"%d%s","password":"wrong"}`, i, big)
		rr := authPostRemote(e, "/api/v1/auth/password/login", payload, "192.0.2.1:1234", "")
		if rr.Code != 400 {
			t.Fatalf("oversized username %d status=%d body=%s", i, rr.Code, rr.Body.String())
		}
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(e)
	var delta int64
	if after.HeapAlloc > before.HeapAlloc {
		delta = int64(after.HeapAlloc - before.HeapAlloc)
	}
	if delta > 8<<20 {
		t.Fatalf("oversized usernames retained %d bytes live heap (want <= 8 MiB)", delta)
	}
}

func TestPasskeyVerifyFreshChallengeRateLimitedPerSource(t *testing.T) {
	e := newTestEnv(t)
	e.authStore.mu.Lock()
	e.authStore.passkeys = append(e.authStore.passkeys, model.Passkey{
		ID: uuid.NewString(), UserID: "x", CredentialID: []byte("cred-1"),
	})
	e.authStore.mu.Unlock()

	const remote = "192.0.2.33:1234"
	limited := false
	for i := 0; i < 12; i++ {
		optsResp := authPostRemote(e, "/api/v1/auth/passkeys/login/options", ``, remote, "")
		if optsResp.Code == 429 {
			limited = true
			break
		}
		if optsResp.Code != 200 {
			t.Fatalf("options %d: status=%d body=%s", i, optsResp.Code, optsResp.Body.String())
		}
		var parsed struct {
			ChallengeID string `json:"challenge_id"`
		}
		if err := json.Unmarshal(optsResp.Body.Bytes(), &parsed); err != nil || parsed.ChallengeID == "" {
			t.Fatalf("parse options %d: %v body=%s", i, err, optsResp.Body.String())
		}
		rr := authPostRemote(e, "/api/v1/auth/passkeys/login/verify?challenge_id="+parsed.ChallengeID, `{}`, remote, "")
		if rr.Code == 429 {
			limited = true
			break
		}
		if rr.Code != 401 {
			t.Fatalf("verify %d: status=%d body=%s", i, rr.Code, rr.Body.String())
		}
	}
	if !limited {
		t.Fatal("fresh-challenge passkey verify failures were not rate limited")
	}

	other := authPostRemote(e, "/api/v1/auth/passkeys/login/options", ``, "198.51.100.20:1234", "")
	if other.Code != 200 {
		t.Fatalf("other source options status=%d body=%s", other.Code, other.Body.String())
	}
	var parsed struct {
		ChallengeID string `json:"challenge_id"`
	}
	if err := json.Unmarshal(other.Body.Bytes(), &parsed); err != nil || parsed.ChallengeID == "" {
		t.Fatalf("parse other options: %v body=%s", err, other.Body.String())
	}
	if rr := authPostRemote(e, "/api/v1/auth/passkeys/login/verify?challenge_id="+parsed.ChallengeID, `{}`, "198.51.100.20:1234", ""); rr.Code != 401 {
		t.Fatalf("other source verify status=%d body=%s want 401 (not limited)", rr.Code, rr.Body.String())
	}
}
