// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"context"
	"encoding/base64"
	"fmt"

	"charm.land/fantasy"
)

// prepareToolImages preserves multimodal tool results across OpenAI-compatible
// and hosted providers whose wire protocols accept images in user messages
// rather than tool-result messages. Each tool result stays paired as text while
// the most recent media preview is appended right after the tool-result batch.
func prepareToolImages(ctx context.Context, opts fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
	latestMessage, latestPart := -1, -1
	for i, msg := range opts.Messages {
		if msg.Role != fantasy.MessageRoleTool {
			continue
		}
		for j, part := range msg.Content {
			if result, ok := part.(fantasy.ToolResultPart); ok {
				if _, ok := result.Output.(fantasy.ToolResultOutputContentMedia); ok {
					latestMessage, latestPart = i, j
				}
			}
		}
	}
	if latestMessage < 0 {
		return ctx, fantasy.PrepareStepResult{}, nil
	}

	out := make([]fantasy.Message, 0, len(opts.Messages)+1)
	var preview []fantasy.MessagePart
	flush := func() {
		if len(preview) > 0 {
			out = append(out, fantasy.Message{Role: fantasy.MessageRoleUser, Content: preview})
			preview = nil
		}
	}

	for i, msg := range opts.Messages {
		if msg.Role != fantasy.MessageRoleTool {
			flush()
			out = append(out, msg)
			continue
		}
		msg.Content = append([]fantasy.MessagePart(nil), msg.Content...)
		for j, part := range msg.Content {
			result, ok := part.(fantasy.ToolResultPart)
			if !ok {
				continue
			}
			media, ok := result.Output.(fantasy.ToolResultOutputContentMedia)
			if !ok {
				continue
			}
			text := media.Text + " [older preview omitted; call the preview tool again for a current capture]"
			if i == latestMessage && j == latestPart {
				data, err := base64.StdEncoding.DecodeString(media.Data)
				if err != nil {
					return ctx, fantasy.PrepareStepResult{}, fmt.Errorf("llm: decode tool image: %w", err)
				}
				text = media.Text + " [preview image follows tool results]"
				preview = append(
					preview,
					fantasy.TextPart{Text: media.Text},
					fantasy.FilePart{Data: data, MediaType: media.MediaType},
				)
			}
			result.Output = fantasy.ToolResultOutputContentText{Text: text}
			msg.Content[j] = result
		}
		out = append(out, msg)
	}
	flush()
	return ctx, fantasy.PrepareStepResult{Messages: out}, nil
}
