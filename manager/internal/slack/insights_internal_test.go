package slack

import (
	"errors"
	"testing"

	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/core/storage"
	"github.com/stretchr/testify/assert"
)

func TestPostFailureReason(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		internal.SlackErrChannelNotFound:   storage.InsightsReasonChannelUnavailable,
		internal.SlackErrIsArchived:        storage.InsightsReasonChannelUnavailable,
		internal.SlackErrIsInactive:        storage.InsightsReasonChannelUnavailable,
		internal.SlackErrEKMAccessDenied:   storage.InsightsReasonChannelUnavailable,
		internal.SlackErrMsgBlocksTooLong:  storage.InsightsReasonInvalidBlocks,
		internal.SlackErrEditWindowClosed:  storage.InsightsReasonMessageNotFound,
		internal.SlackErrInvalidBlocks:     storage.InsightsReasonInvalidBlocks,
		internal.SlackErrNotInChannel:      storage.InsightsReasonNotInChannel,
		internal.SlackErrMessageNotFound:   storage.InsightsReasonMessageNotFound,
		internal.SlackErrCantUpdateMessage: storage.InsightsReasonMessageNotFound,
		internal.SlackErrCantDeleteMessage: storage.InsightsReasonMessageNotFound,
		"ratelimited":                      storage.InsightsReasonAPIError,
	}

	for slackErr, want := range tests {
		assert.Equal(t, want, postFailureReason(errors.New(slackErr)), slackErr)
	}
}

func TestIsIgnorableDeleteError(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		internal.SlackErrChannelNotFound:   true,
		internal.SlackErrIsArchived:        true,
		internal.SlackErrIsInactive:        true,
		internal.SlackErrMessageNotFound:   true,
		internal.SlackErrCantUpdateMessage: true,
		internal.SlackErrCantDeleteMessage: true,
		internal.SlackErrEditWindowClosed:  true,
		internal.SlackErrNotInChannel:      false,
		internal.SlackErrInvalidBlocks:     false,
		internal.SlackErrFatalError:        false,
		"unknown":                          false,
	}

	for slackErr, want := range tests {
		assert.Equal(t, want, isIgnorableDeleteError(errors.New(slackErr)), slackErr)
	}
}
