package retry

import "time"

// ShortenForTest makes the backoff base d for the rest of the test, so a
// retried call costs milliseconds; it returns nothing to restore, the policy
// constants themselves are never changed.
func ShortenForTest(t interface{ Cleanup(func()) }, d time.Duration) {
	old := backoffBase
	backoffBase = d
	t.Cleanup(func() { backoffBase = old })
}
