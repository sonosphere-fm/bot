package application

import "testing"

func TestAlbumEditionGuesses(t *testing.T) {
	for _, guess := range []string{"bad", "BAD!", "Bad (Remastered)", "bad deluxe", "Bad! (Remastered)", "Bad 25th Anniversary"} {
		if !matchesGameAnswer("pixel", "Bad 25th Anniversary", guess) {
			t.Errorf("rejected album guess %q", guess)
		}
	}
	for _, tc := range []struct{ kind, answer, guess string }{
		{"pixel", "Bad 25th Anniversary", "badly"},
		{"pixel", "Bad 25th Anniversary", "michael jackson"},
		{"pixel", "Bad 25th Anniversary", ""},
		{"pixel", "The Dark Side of the Moon", "moon"},
		{"jumble", "Deluxe", ""},
		{"jumble", "Artist (Deluxe)", "Artist"},
	} {
		if matchesGameAnswer(tc.kind, tc.answer, tc.guess) {
			t.Errorf("accepted unrelated guess %+v", tc)
		}
	}
}
