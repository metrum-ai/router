// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Each turn contains an ordered list of sanitized AG-UI frames. Previously
// published entries stay immutable while a run appends progress. The final
// text and terminal frame have reserved space even when optional events fill
// the journal. The retention window drops complete turns.
const assistantTranscriptBytes = 1 << 20

type assistantTurnJournal struct {
	frames      []json.RawMessage
	bytes       int
	answer      string
	results     int
	visuals     int
	userID      string
	textStarted bool
	finished    bool
}

func (j *assistantTurnJournal) append(kind string, fields map[string]any, limit int) bool {
	fields["type"] = kind
	frame, err := json.Marshal(fields)
	if err != nil || j.bytes+len(frame)+1 > limit {
		return false
	}
	j.frames = append(j.frames, frame)
	j.bytes += len(frame) + 1
	return true
}

func (turn *assistantSessionTurn) journalProgress(final bool) {
	j := &turn.journal
	if j.finished {
		return
	}
	if len(j.frames) == 0 {
		j.userID = fmt.Sprintf("%s-%d", turn.ID, turn.Sequence)
		j.bytes = 2
		j.append("RUN_STARTED", map[string]any{"threadId": turn.ID, "runId": j.userID}, assistantTranscriptBytes/2)
		j.append("MESSAGES_SNAPSHOT", map[string]any{"messages": []map[string]string{{"id": j.userID, "role": "user", "content": turn.Stored.Question}}}, assistantTranscriptBytes/2)
	}
	answer := turn.Stored.Answer
	if j.answer != answer {
		limit := assistantTranscriptBytes / 2
		if final {
			limit = assistantTranscriptBytes - 1024
		}
		messageID := j.userID + "-answer"
		if !j.textStarted {
			j.textStarted = j.append("TEXT_MESSAGE_START", map[string]any{"role": "assistant", "messageId": messageID}, limit)
		}
		var saved bool
		if strings.HasPrefix(answer, j.answer) {
			saved = j.append("TEXT_MESSAGE_CONTENT", map[string]any{"messageId": messageID, "delta": answer[len(j.answer):]}, limit)
		} else {
			// The redactor or saved-history cap replaced earlier text.
			saved = j.append("MESSAGES_SNAPSHOT", map[string]any{"messages": []map[string]string{
				{"id": j.userID, "role": "user", "content": turn.Stored.Question},
				{"id": messageID, "role": "assistant", "content": answer},
			}}, limit)
		}
		if saved {
			j.answer = answer
		}
	}
	for ; j.results < len(turn.Stored.Results); j.results++ {
		r := turn.Stored.Results[j.results]
		j.append("CUSTOM", map[string]any{"name": r.Name, "value": r.Value}, assistantTranscriptBytes/2)
	}
	for ; j.visuals < len(turn.Stored.Visuals); j.visuals++ {
		j.append("ACTIVITY_SNAPSHOT", map[string]any{
			"messageId": fmt.Sprintf("%s-visual-%d", j.userID, j.visuals), "activityType": visualActivityType,
			"content": map[string]any{"generating": false, "initialHeight": 240, "htmlComplete": true, "html": []string{turn.Stored.Visuals[j.visuals]}},
		}, assistantTranscriptBytes/2)
	}
	if final {
		if j.textStarted {
			j.append("TEXT_MESSAGE_END", map[string]any{"messageId": j.userID + "-answer"}, assistantTranscriptBytes)
		}
		j.finished = j.append("RUN_FINISHED", map[string]any{"threadId": turn.ID, "runId": j.userID}, assistantTranscriptBytes)
	}
}

// Tool arguments and tool response bodies can contain private inputs or
// one-time credentials. Their public result cards are captured separately
// after allowlisting and redaction.
func (turn *assistantSessionTurn) journalProtocol(kind string, fields map[string]any) {
	j := &turn.journal
	safe := map[string]any{}
	switch kind {
	case "TOOL_CALL_START", "TOOL_CALL_ARGS", "TOOL_CALL_END", "TOOL_CALL_RESULT":
		// The server generates the ordinal. Do not retain the caller's run ID.
		id, _ := fields["toolCallId"].(string)
		i := strings.LastIndex(id, "-tool-")
		if i < 0 {
			return
		}
		safe["toolCallId"] = j.userID + id[i:]
		switch kind {
		case "TOOL_CALL_START":
			safe["toolCallName"] = fields["toolCallName"]
		case "TOOL_CALL_ARGS":
			safe["delta"] = "{}"
		case "TOOL_CALL_RESULT":
			safe["messageId"], safe["role"], safe["content"] = j.userID+id[i:]+"-result", "tool", "[redacted]"
		}
	case "RUN_ERROR":
		safe["code"], safe["message"] = fields["code"], "The assistant run did not complete."
	default:
		return
	}
	j.append(kind, safe, assistantTranscriptBytes/2)
}

func decodeAssistantTranscript(raw []byte) (assistantStoredTurn, error) {
	var stored assistantStoredTurn
	if len(raw) == 0 || raw[0] != '[' {
		err := json.Unmarshal(raw, &stored)
		return stored, err
	}
	var frames []struct {
		Type     string
		Delta    string
		Messages []struct{ Role, Content string }
		Name     string
		Value    json.RawMessage
		Content  json.RawMessage
	}
	if err := json.Unmarshal(raw, &frames); err != nil {
		return stored, err
	}
	var answer strings.Builder
	for _, frame := range frames {
		switch frame.Type {
		case "MESSAGES_SNAPSHOT":
			answer.Reset()
			for _, message := range frame.Messages {
				switch message.Role {
				case "user":
					stored.Question = message.Content
				case "assistant":
					answer.WriteString(message.Content)
				}
			}
		case "TEXT_MESSAGE_CONTENT":
			answer.WriteString(frame.Delta)
		case "CUSTOM":
			stored.Results = append(stored.Results, assistantStoredResult{Name: frame.Name, Value: frame.Value})
		case "ACTIVITY_SNAPSHOT":
			var content struct{ HTML []string }
			if err := json.Unmarshal(frame.Content, &content); err != nil {
				return stored, err
			}
			stored.Visuals = append(stored.Visuals, content.HTML...)
		}
	}
	stored.Answer = answer.String()
	return stored, nil
}
