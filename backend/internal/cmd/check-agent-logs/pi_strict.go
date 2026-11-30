// Pi strict validation checks nested content blocks in offline Pi protocol logs.

package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	pidto "github.com/maruel/genai/providers/pi"
)

// validatePiStrictContentBlocks validates known Pi message and tool-result
// content paths after the outer Pi record has been decoded strictly.
func validatePiStrictContentBlocks(typ pidto.EventType, data []byte) error {
	switch typ {
	case pidto.EventAgentEnd:
		var raw piAgentEndContentProbe
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		for _, message := range raw.Messages {
			if err := validatePiStrictAgentMessage(message); err != nil {
				return err
			}
		}
	case pidto.EventEntryAppended:
		var raw piEntryAppendedContentProbe
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		return validatePiStrictSessionEntry(raw.Entry)
	case pidto.EventMessageStart, pidto.EventMessageEnd, pidto.EventTurnEnd:
		var raw piMessageEventContentProbe
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		return validatePiStrictAgentMessage(raw.Message)
	case pidto.EventMessageUpdate:
		var raw piMessageEventContentProbe
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		if err := validatePiStrictAgentMessage(raw.Message); err != nil {
			return err
		}
		return validatePiStrictAssistantMessageEvent(raw.AssistantMessageEvent)
	case pidto.EventToolExecUpdate, pidto.EventToolExecEnd:
		var raw piToolExecutionContentProbe
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		if err := validatePiStrictToolExecutionResult(raw.PartialResult); err != nil {
			return err
		}
		return validatePiStrictToolExecutionResult(raw.Result)
	case pidto.EventResponse:
		return validatePiStrictResponse(data)
	default:
		return nil
	}
	return nil
}

// Content probes retain nested JSON until strict decoding can reject unknown
// content-block fields. They are not Pi wire DTOs; use pidto's DTOs for those.
type piResponseContentProbe struct {
	Command pidto.EventType `json:"command"`
	Data    jsontext.Value  `json:"data"`
}

type piGetMessagesContentProbe struct {
	Messages []jsontext.Value `json:"messages"`
}

type piEntriesContentProbe struct {
	Entries []jsontext.Value `json:"entries"`
}

type piTreeContentProbe struct {
	Tree []piSessionTreeContentProbe `json:"tree"`
}

type piSessionTreeContentProbe struct {
	Entry    jsontext.Value              `json:"entry"`
	Children []piSessionTreeContentProbe `json:"children"`
}

type piAgentMessageContentProbe struct {
	Content jsontext.Value `json:"content"`
}

type piAgentEndContentProbe struct {
	Messages []jsontext.Value `json:"messages"`
}

type piMessageEventContentProbe struct {
	Message               jsontext.Value `json:"message"`
	AssistantMessageEvent jsontext.Value `json:"assistantMessageEvent"`
}

type piAssistantMessageEventContentProbe struct {
	Error   jsontext.Value `json:"error"`
	Message jsontext.Value `json:"message"`
	Partial jsontext.Value `json:"partial"`
}

type piToolExecutionContentProbe struct {
	PartialResult jsontext.Value `json:"partialResult"`
	Result        jsontext.Value `json:"result"`
}

type piToolExecutionResultContentProbe struct {
	Content jsontext.Value `json:"content"`
}

type piEntryAppendedContentProbe struct {
	Entry jsontext.Value `json:"entry"`
}

type piSessionEntryContentProbe struct {
	Content     jsontext.Value `json:"content"`
	Message     jsontext.Value `json:"message"`
	Replacement jsontext.Value `json:"replacement"`
}

func validatePiStrictResponse(data []byte) error {
	var raw piResponseContentProbe
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw.Command {
	case pidto.CmdGetMessages:
		var messages piGetMessagesContentProbe
		if err := json.Unmarshal(raw.Data, &messages); err != nil {
			return err
		}
		for _, message := range messages.Messages {
			if err := validatePiStrictAgentMessage(message); err != nil {
				return err
			}
		}
	case pidto.CmdGetEntries:
		var entries piEntriesContentProbe
		if err := json.Unmarshal(raw.Data, &entries); err != nil {
			return err
		}
		for _, entry := range entries.Entries {
			if err := validatePiStrictSessionEntry(entry); err != nil {
				return err
			}
		}
	case pidto.CmdGetTree:
		var tree piTreeContentProbe
		if err := json.Unmarshal(raw.Data, &tree); err != nil {
			return err
		}
		for _, node := range tree.Tree {
			if err := validatePiStrictSessionTreeNode(node); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	return nil
}

func validatePiStrictSessionTreeNode(node piSessionTreeContentProbe) error {
	if err := validatePiStrictSessionEntry(node.Entry); err != nil {
		return err
	}
	for _, child := range node.Children {
		if err := validatePiStrictSessionTreeNode(child); err != nil {
			return err
		}
	}
	return nil
}

func validatePiStrictAgentMessage(data jsontext.Value) error {
	if isEmptyJSON(data) {
		return nil
	}
	var raw piAgentMessageContentProbe
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	return validatePiStrictContentBlockArray(raw.Content)
}

func validatePiStrictAssistantMessageEvent(data jsontext.Value) error {
	if isEmptyJSON(data) {
		return nil
	}
	var raw piAssistantMessageEventContentProbe
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, message := range []jsontext.Value{raw.Error, raw.Message, raw.Partial} {
		if err := validatePiStrictAgentMessage(message); err != nil {
			return err
		}
	}
	return nil
}

func validatePiStrictToolExecutionResult(data jsontext.Value) error {
	if isEmptyJSON(data) {
		return nil
	}
	var raw piToolExecutionResultContentProbe
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	return validatePiStrictContentBlockArray(raw.Content)
}

func validatePiStrictSessionEntry(data jsontext.Value) error {
	if isEmptyJSON(data) {
		return nil
	}
	var raw piSessionEntryContentProbe
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if err := validatePiStrictAgentMessage(raw.Message); err != nil {
		return err
	}
	if err := validatePiStrictAgentMessage(raw.Replacement); err != nil {
		return err
	}
	return validatePiStrictContentBlockArray(raw.Content)
}

func validatePiStrictContentBlockArray(data jsontext.Value) error {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		return nil
	}
	var blocks []pidto.ContentBlock
	if err := strictDecode(data, &blocks); err != nil {
		return fmt.Errorf("content blocks: %w", err)
	}
	return nil
}
