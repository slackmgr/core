package views

import (
	"strings"

	"github.com/slack-go/slack"
	"github.com/slackmgr/types"
)

// maxCheckboxOptionTextLength is Slack's limit for the text of a checkbox option.
// It is lower than [types.MaxCheckboxOptionValueLength], so option values must be truncated when used as text.
const maxCheckboxOptionTextLength = 75

// WebhookInputView returns the blocks of the confirmation dialog for a webhook.
//
// Slack rejects the whole dialog if a label or an option text is empty, or if a checkbox group has no options.
// Alert validation rejects all of these, but issues saved before it did can still have them. So inputs without a label are labelled with their ID, options without
// text show their value, and checkbox groups without options are left out.
func WebhookInputView(webhook *types.Webhook) []slack.Block {
	blocks := []slack.Block{}

	if webhook == nil {
		return blocks
	}

	var header *slack.TextBlockObject

	if webhook.ConfirmationText != "" {
		header = slack.NewTextBlockObject(slack.MarkdownType, webhook.ConfirmationText, false, false)
	} else {
		header = slack.NewTextBlockObject(slack.PlainTextType, "Please confirm that you wish to post this webhook", false, false)
	}

	blocks = append(blocks, slack.NewSectionBlock(header, nil, nil))

	for _, input := range webhook.PlainTextInput {
		blocks = append(blocks, createStringInputBlock(input))
	}

	for _, input := range webhook.CheckboxInput {
		if len(input.Options) == 0 {
			continue
		}

		blocks = append(blocks, createCheckboxInputBlock(input))
	}

	return blocks
}

func createStringInputBlock(input *types.WebhookPlainTextInput) *slack.InputBlock {
	label := slack.NewTextBlockObject(slack.PlainTextType, textOrDefault(input.Description, input.ID), false, false)

	inputElement := slack.NewPlainTextInputBlockElement(nil, input.ID)
	inputElement.Multiline = input.Multiline

	if input.MinLength > 0 {
		inputElement.MinLength = input.MinLength
	}

	if input.MaxLength > 0 {
		inputElement.MaxLength = input.MaxLength
	}

	inputElement.InitialValue = input.InitialValue

	block := slack.NewInputBlock(input.ID, label, nil, inputElement)

	// Slack requires a value in every input block not marked optional, regardless of the element's min length.
	block.Optional = input.MinLength == 0

	return block
}

func createCheckboxInputBlock(input *types.WebhookCheckboxInput) *slack.InputBlock {
	label := slack.NewTextBlockObject(slack.PlainTextType, textOrDefault(input.Label, input.ID), false, false)

	checkboxGroup := slack.NewCheckboxGroupsBlockElement(input.ID)

	for _, option := range input.Options {
		optionBlock := slack.OptionBlockObject{
			Text:  slack.NewTextBlockObject(slack.PlainTextType, checkboxOptionText(option), false, false),
			Value: option.Value,
		}

		checkboxGroup.Options = append(checkboxGroup.Options, &optionBlock)

		if option.Selected {
			checkboxGroup.InitialOptions = append(checkboxGroup.InitialOptions, &optionBlock)
		}
	}

	block := slack.NewInputBlock(input.ID, label, nil, checkboxGroup)

	block.Optional = true

	return block
}

// checkboxOptionText returns the text of the option, or its value (truncated to Slack's limit) if the text is blank.
func checkboxOptionText(option *types.WebhookCheckboxOption) string {
	// The value is only required to be non-empty, so it can be blank too.
	text := textOrDefault(option.Text, textOrDefault(option.Value, "Option"))

	if runes := []rune(text); len(runes) > maxCheckboxOptionTextLength {
		return string(runes[:maxCheckboxOptionTextLength-1]) + "…"
	}

	return text
}

// textOrDefault returns text, or fallback if text is empty or only whitespace.
func textOrDefault(text, fallback string) string {
	if strings.TrimSpace(text) == "" {
		return fallback
	}

	return text
}
