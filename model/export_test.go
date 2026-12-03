package model

import "testing"

// SetKeyChunk makes queries that match rows by key bind at most n keys
// each until t ends.
func SetKeyChunk(t testing.TB, n int) {
	held := keyChunk
	keyChunk = n
	t.Cleanup(func() { keyChunk = held })
}
