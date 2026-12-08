package slack

import (
	"strings"
	"testing"
	"unicode/utf8"

	slackapi "github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
)

func TestNewHeaderBlock(t *testing.T) {
	t.Parallel()

	text := newPlainTextTextBlock("foo")
	foo := slackapi.NewHeaderBlock(text)
	assert.NotNil(t, foo)
}

func TestTextBlocksRemoveEveryoneMentions(t *testing.T) {
	t.Parallel()

	in := "a <!everyone> b <!everyone|everyone> c <@everyone|all of you> d <!here> e @everyone"

	assert.Equal(t, "a *@\u2060everyone* b *@\u2060everyone* c *@\u2060everyone* d <!here> e @\u2060everyone", newMrkdwnTextBlock(in).Text)
	assert.Equal(t, "a @\u2060everyone b @\u2060everyone c @\u2060everyone d <!here> e @\u2060everyone", newPlainTextTextBlock(in).Text)
}

func TestFindCutPoint(t *testing.T) {
	t.Parallel()

	t.Run("space inside a labelled mention", func(t *testing.T) {
		t.Parallel()
		// The last space in the window is inside the label of the mention, which starts at byte 2650.
		s := strings.Repeat("a", 2650) + "<@U1|Jane Doe>" + strings.Repeat("b", 300)
		cut := findCutPoint(s)
		assert.Equal(t, 2650, cut)
		assert.True(t, strings.HasPrefix(s[cut:], "<@U1|Jane Doe>"))
	})

	t.Run("hard cut inside a long link", func(t *testing.T) {
		t.Parallel()
		s := strings.Repeat("a", 2600) + "<https://example.com/" + strings.Repeat("x", 300) + "|link>" + strings.Repeat("b", 100)
		cut := findCutPoint(s)
		assert.Equal(t, 2600, cut)
	})

	t.Run("token before the cut is not affected", func(t *testing.T) {
		t.Parallel()
		s := strings.Repeat("a", 2550) + "<@U1> " + strings.Repeat("b", 400)
		cut := findCutPoint(s)
		assert.Equal(t, 2556, cut)
	})

	t.Run("stray angle bracket is not a token", func(t *testing.T) {
		t.Parallel()
		s := strings.Repeat("a", 2600) + "x < y and " + strings.Repeat("b", 400)
		cut := findCutPoint(s)
		assert.Equal(t, 2610, cut, "the cut is not moved back to the stray <")
	})

	// base returns a string of exactly n ASCII bytes.
	base := func(n int) string { return strings.Repeat("a", n) }

	t.Run("double newline in window", func(t *testing.T) {
		t.Parallel()
		// Place "\n\n" at byte 2600 (within [2500,2700]).
		s := base(2600) + "\n\n" + base(200)
		cut := findCutPoint(s)
		assert.Equal(t, 2602, cut) // after the two newline bytes
		assert.True(t, utf8.ValidString(s[:cut]))
	})

	t.Run("single newline in window, no double newline", func(t *testing.T) {
		t.Parallel()
		s := base(2600) + "\n" + base(200)
		cut := findCutPoint(s)
		assert.Equal(t, 2601, cut)
	})

	t.Run("space in window, no newlines", func(t *testing.T) {
		t.Parallel()
		s := base(2600) + " " + base(200)
		cut := findCutPoint(s)
		assert.Equal(t, 2601, cut)
	})

	t.Run("double newline preferred over single newline", func(t *testing.T) {
		t.Parallel()
		// Single newline at 2550, double newline at 2600.
		s := base(2550) + "\n" + base(49) + "\n\n" + base(200)
		cut := findCutPoint(s)
		assert.Equal(t, 2602, cut) // double newline wins
	})

	t.Run("no natural break falls back to 2700", func(t *testing.T) {
		t.Parallel()
		s := base(3000)
		cut := findCutPoint(s)
		assert.Equal(t, 2700, cut)
	})

	t.Run("multi-byte UTF-8 straddles 2700, no breaks", func(t *testing.T) {
		t.Parallel()
		// Build a string where a 3-byte rune straddles byte 2700.
		// '€' is 3 bytes (0xE2 0x82 0xAC). Place it so its first byte is at 2699.
		prefix := base(2699)
		s := prefix + "€" + base(100) // '€' occupies bytes 2699,2700,2701
		cut := findCutPoint(s)
		// Cut must be at a valid UTF-8 boundary, so it should walk back to 2699.
		assert.Equal(t, 2699, cut)
		assert.True(t, utf8.ValidString(s[:cut]))
	})
}

func TestFormatAlertCount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		count int
		want  string
	}{
		{"zero", 0, "0"},
		{"single digit", 7, "7"},
		{"three digits", 999, "999"},
		{"four digits", 8017, "8,017"},
		{"five digits", 80170, "80,170"},
		{"six digits avoids hex color", 100000, "100,000"},
		{"seven digits", 1234567, "1,234,567"},
		{"negative", -100000, "-100,000"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, formatAlertCount(tt.count))
		})
	}
}

// botUserIDSlackAPI is a [slackAPI] that only implements BotUserID.
type botUserIDSlackAPI struct {
	slackAPI // Unused methods panic

	botUserID string
}

func (a *botUserIDSlackAPI) BotUserID() string { return a.botUserID }

func TestClient_BotUserID(t *testing.T) {
	t.Parallel()

	c := &Client{api: &botUserIDSlackAPI{botUserID: "UBOT"}}
	assert.Equal(t, "UBOT", c.BotUserID())
}
