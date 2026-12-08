package internal

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLookupUserIDByEmail(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		respond map[string]any
		wantID  string
		wantErr error
	}{
		{
			name:    "found",
			respond: map[string]any{"ok": true, "user": map[string]any{"id": "U123"}},
			wantID:  "U123",
		},
		{
			name:    "not found",
			respond: map[string]any{"ok": false, "error": SlackErrUsersNotFound},
			wantErr: ErrUserNotFound,
		},
		{
			name:    "deactivated",
			respond: map[string]any{"ok": true, "user": map[string]any{"id": "U123", "deleted": true}},
			wantErr: ErrUserNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32

			c := newTestSlackAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assert.Equal(t, "/users.lookupByEmail", r.URL.Path)
				assert.NoError(t, r.ParseForm())
				assert.Equal(t, "someone@example.com", r.Form.Get("email"))
				writeJSON(w, tt.respond)
			})

			for range 2 {
				userID, err := c.LookupUserIDByEmail(t.Context(), "  Someone@Example.com ")
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
				} else {
					require.NoError(t, err)
				}

				assert.Equal(t, tt.wantID, userID)
			}

			assert.Equal(t, int32(1), calls.Load(), "the second lookup is served from the cache")
		})
	}

	t.Run("empty email", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, func(http.ResponseWriter, *http.Request) {
			t.Error("unexpected Slack call")
		})

		_, err := c.LookupUserIDByEmail(t.Context(), " ")
		require.ErrorContains(t, err, "email cannot be empty")
	})

	t.Run("other error", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"ok": false, "error": SlackErrMissingScope})
		})

		_, err := c.LookupUserIDByEmail(t.Context(), "someone@example.com")
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrUserNotFound)
	})

	t.Run("not connected", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, nil)
		c.connected = false

		_, err := c.LookupUserIDByEmail(t.Context(), "someone@example.com")
		require.ErrorIs(t, err, ErrNotConnected)
	})
}

func TestLookupUserIDByEmailNoWait(t *testing.T) {
	t.Parallel()

	t.Run("found", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"ok": true, "user": map[string]any{"id": "U123"}})
		})

		userID, err := c.LookupUserIDByEmailNoWait(t.Context(), "someone@example.com")
		require.NoError(t, err)
		assert.Equal(t, "U123", userID)
	})

	t.Run("rate limited call is not retried", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32

		c := newTestSlackAPIClient(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		})

		_, err := c.LookupUserIDByEmailNoWait(t.Context(), "someone@example.com")
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrUserNotFound)
		assert.Equal(t, int32(1), calls.Load())
	})
}

func TestOpenDirectMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		respond map[string]any
		wantID  string
		wantErr error
	}{
		{
			name:    "opened",
			respond: map[string]any{"ok": true, "channel": map[string]any{"id": "D123"}},
			wantID:  "D123",
		},
		{name: "user not found", respond: map[string]any{"ok": false, "error": SlackErrUserNotFound}, wantErr: ErrDirectMessageUnavailable},
		{name: "user disabled", respond: map[string]any{"ok": false, "error": SlackErrUserDisabled}, wantErr: ErrDirectMessageUnavailable},
		{name: "user not visible", respond: map[string]any{"ok": false, "error": SlackErrUserNotVisible}, wantErr: ErrDirectMessageUnavailable},
		{name: "bot user", respond: map[string]any{"ok": false, "error": SlackErrCannotDMBot}, wantErr: ErrDirectMessageUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32

			c := newTestSlackAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assert.Equal(t, "/conversations.open", r.URL.Path)
				assert.NoError(t, r.ParseForm())
				assert.Equal(t, "U123", r.Form.Get("users"))
				writeJSON(w, tt.respond)
			})

			for range 2 {
				channelID, err := c.OpenDirectMessage(t.Context(), " U123 ")
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
				} else {
					require.NoError(t, err)
				}

				assert.Equal(t, tt.wantID, channelID)
			}

			assert.Equal(t, int32(1), calls.Load(), "the second call is served from the cache")
		})
	}

	t.Run("empty user ID", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, func(http.ResponseWriter, *http.Request) {
			t.Error("unexpected Slack call")
		})

		_, err := c.OpenDirectMessage(t.Context(), "")
		require.ErrorContains(t, err, "userID cannot be empty")
	})

	t.Run("no channel in response", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"ok": true})
		})

		_, err := c.OpenDirectMessage(t.Context(), "U123")
		require.ErrorContains(t, err, "returned no channel")
	})

	t.Run("other error", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"ok": false, "error": SlackErrMissingScope})
		})

		_, err := c.OpenDirectMessage(t.Context(), "U123")
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrDirectMessageUnavailable)
	})

	t.Run("not connected", func(t *testing.T) {
		t.Parallel()

		c := newTestSlackAPIClient(t, nil)
		c.connected = false

		_, err := c.OpenDirectMessage(t.Context(), "U123")
		require.ErrorIs(t, err, ErrNotConnected)
	})
}
