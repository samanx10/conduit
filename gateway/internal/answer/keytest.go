package answer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/retrieval"
)

// Testing a stored key (audit CUX-19): one tiny answer through the same
// provider client a real question uses, so a typo in the key, a wrong model
// name or an unreachable base URL shows up in Settings, not in the first Ask.

// KeyTestTimeout bounds one test call.
const KeyTestTimeout = 20 * time.Second

// ErrNoKey means the tenant has no stored key to test.
var ErrNoKey = errors.New("no provider key is stored")

// KeyTest is the outcome of one test call. Error is safe to show: like every
// provider error here it carries a status code or a fixed phrase, never the
// key or the provider's body.
type KeyTest struct {
	OK        bool   `json:"ok"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// The test is a real answer request with one passage and a question it
// answers, so it exercises the prompt, auth, model name and response parsing.
var keyTestPassages = []Passage{{N: 1, Hit: retrieval.Hit{
	ChunkID: "c_0", Title: "Connection test", Text: "The connection test passes when the reply says ready.",
}}}

const keyTestQuestion = "Reply with the one word the connection test needs."

// Test makes one call with the tenant's stored key. A failed call is a
// result (OK false), not an error; errors are for no key or a key the
// gateway can't open.
func (k *KeyStore) Test(ctx context.Context, tenant string) (KeyTest, error) {
	if !k.Enabled() {
		return KeyTest{}, ErrDisabled
	}
	info, err := k.Get(ctx, tenant)
	if err != nil {
		return KeyTest{}, err
	}
	if !info.Configured {
		return KeyTest{}, ErrNoKey
	}
	model, err := k.ModelFor(ctx, tenant)
	if err != nil {
		return KeyTest{}, err
	}
	if model == nil {
		return KeyTest{}, ErrNoKey
	}
	res := KeyTest{Provider: info.Provider, Model: info.Model}
	callCtx, cancel := context.WithTimeout(ctx, KeyTestTimeout)
	defer cancel()
	start := time.Now()
	_, err = model.Answer(callCtx, keyTestQuestion, keyTestPassages)
	res.LatencyMS = time.Since(start).Milliseconds()
	switch {
	case err == nil:
		res.OK = true
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		res.Error = "the provider did not answer within " + KeyTestTimeout.String()
	default:
		res.Error = lastSegment(err.Error())
	}
	return res, nil
}

// lastSegment keeps the innermost reason ("provider returned 401").
func lastSegment(msg string) string {
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		return msg[i+2:]
	}
	return msg
}
