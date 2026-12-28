package server_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"
)

func (e *env) startLogin() (device, code string) {
	e.t.Helper()
	status, body := e.do("POST", "/v1/cli/logins", "", map[string]any{"client_name": "laptop\n"})
	if status != http.StatusCreated {
		e.t.Fatalf("start: %d %v", status, body)
	}
	device, code = body["device_code"].(string), body["user_code"].(string)
	if !strings.HasSuffix(body["verification_url"].(string), "/app/cli?code="+code) {
		e.t.Fatalf("verification_url: %v", body["verification_url"])
	}
	return device, code
}

func TestCLILogin(t *testing.T) {
	e := newEnv(t, generous)
	admin := e.admin(e.tenantA)
	claim := func(device string) (int, map[string]any) {
		return e.do("POST", "/v1/cli/token", "", map[string]any{"device_code": device})
	}

	device, code := e.startLogin()
	if _, body := claim(device); body["code"] != "authorization_pending" {
		t.Fatalf("before approval: %v", body)
	}
	if _, body := claim(device); body["code"] != "slow_down" {
		t.Fatalf("polled twice at once: %v", body)
	}
	if status, body := e.do("GET", "/v1/cli/logins/"+code, admin, nil); status != http.StatusOK || body["client_name"] != "laptop" {
		t.Fatalf("page: %d %v", status, body)
	}
	if status, body := e.do("POST", "/v1/cli/logins/"+strings.ToLower(code)+"/approve", admin, nil); status != http.StatusNoContent {
		t.Fatalf("approve: %d %v", status, body)
	}
	if status, _ := e.do("POST", "/v1/cli/logins/"+code+"/approve", admin, nil); status != http.StatusNotFound {
		t.Fatalf("approved twice: %d", status)
	}

	// Two polls at once give one key.
	var mu sync.Mutex
	var wg sync.WaitGroup
	keys := []string{}
	for range 2 {
		wg.Go(func() {
			_, body := claim(device)
			if k, ok := body["api_key"].(string); ok {
				mu.Lock()
				defer mu.Unlock()
				keys = append(keys, k)
			}
		})
	}
	wg.Wait()
	if len(keys) != 1 {
		t.Fatalf("keys given: %d", len(keys))
	}
	if _, body := claim(device); body["code"] != "expired_token" {
		t.Fatalf("claimed again: %v", body)
	}
	key := keys[0]

	if status, body := e.do("GET", "/v1/tools", key, nil); status != http.StatusOK {
		t.Fatalf("list tools: %d %v", status, body)
	}
	_, code2 := e.startLogin()
	for _, route := range [][2]string{
		{"GET", "/v1/policies"}, {"PUT", "/v1/policies"}, {"GET", "/v1/settings/api-keys"}, {"POST", "/v1/settings/api-keys"},
		{"POST", "/v1/approvals/00000000-0000-4000-8000-000000000001/approve"}, {"POST", "/v1/approvals/reject"},
		{"PUT", "/v1/workspace/settings"}, {"POST", "/v1/config/apply"}, {"POST", "/v1/cli/logins/" + code2 + "/approve"},
	} {
		status, body := e.do(route[0], route[1], key, nil)
		if status != http.StatusForbidden || body["code"] != "CLI_KEY_NOT_ALLOWED" {
			t.Errorf("%s %s with a CLI key: %d %v", route[0], route[1], status, body)
		}
	}

	refused, code3 := e.startLogin()
	if status, _ := e.do("POST", "/v1/cli/logins/"+code3+"/deny", admin, nil); status != http.StatusNoContent {
		t.Fatalf("deny: %d", status)
	}
	if _, body := claim(refused); body["code"] != "access_denied" {
		t.Fatalf("denied: %v", body)
	}
}
