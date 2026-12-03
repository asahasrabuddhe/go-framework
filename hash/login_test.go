package hash

import (
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestFailedLoginsCostTheSameWhateverRoundsTheAccountHashUsed(t *testing.T) {
	older, _ := Hasher{Rounds: 5}.Make("secret")
	current, _ := Hasher{Rounds: 8}.Make("secret")

	padding := 0
	generate = func(_ []byte, rounds int) ([]byte, error) {
		padding += 1 << rounds

		return nil, nil
	}
	t.Cleanup(func() { generate = bcrypt.GenerateFromPassword })

	hasher := Hasher{Rounds: 8}
	for _, tt := range []struct {
		hashed  string
		checked int
	}{
		{"", 0},
		{"$2y$garbage", 0},
		{older, 1 << 5},
		{current, 1 << 8},
	} {
		padding = 0
		if hasher.CheckLogin("wrong", tt.hashed) {
			t.Fatalf("CheckLogin(%q) = true", tt.hashed)
		}
		if work := tt.checked + padding; work != 1<<8 {
			t.Errorf("failing against %q did %d units of bcrypt work, want %d", tt.hashed, work, 1<<8)
		}
	}

	padding = 0
	if !hasher.CheckLogin("secret", older) || padding != 0 {
		t.Errorf("a successful login against an older hash padded %d units of work", padding)
	}
}
