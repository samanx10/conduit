package auth

import (
	"testing"
	"time"
)

// ShortenFirstFetch makes RemoteKeySet retry its first fetch every retry,
// backing off to most, for the rest of the test.
func ShortenFirstFetch(t *testing.T, retry, most time.Duration) {
	t.Helper()
	oldRetry, oldMost := firstFetchRetry, firstFetchMaxRetry
	firstFetchRetry, firstFetchMaxRetry = retry, most
	t.Cleanup(func() { firstFetchRetry, firstFetchMaxRetry = oldRetry, oldMost })
}

// ShortenFirstFetchStuck makes RemoteKeySet log missing keys as an error
// after d instead of five minutes, for the rest of the test.
func ShortenFirstFetchStuck(t *testing.T, d time.Duration) {
	t.Helper()
	old := firstFetchStuck
	firstFetchStuck = d
	t.Cleanup(func() { firstFetchStuck = old })
}
