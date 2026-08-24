package chatgpt

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
)

const defaultMaxStreamHandoffs = 64

type streamHandoff struct {
	Token          string
	ConversationID string
}

type streamSegmentResult struct {
	Handoff *streamHandoff
	SawDone bool
}

// consumeConversationStream keeps one decoder alive across ChatGPT Web stream
// handoffs. The resumed stream can contain only patch frames that refer to the
// message tree established by the initial response, so resetting decoder state
// between HTTP responses would lose text.
func (c *Client) consumeConversationStream(
	ctx context.Context,
	initial io.Reader,
	token, cookie, accountID string,
	baseHeaders map[string]string,
	turnTraceID string,
	emit func(Event) error,
) error {
	debugWire := os.Getenv("GPTWEB_DEBUG_WIRE") == "1"

	// Resumed segments rebuild the message tree from scratch: their text is
	// reconciled against the turn ledger inside the decoder (replayArmed) so
	// already-delivered bytes are absorbed while genuine continuation flows.
	// A blanket suppression would truncate answers the server splits across
	// segments, so reconciliation replaces it.
	decoder := &webSSEDecoder{emit: emit}

	result, err := parseWebSSESegment(initial, decoder)
	if err != nil {
		return err
	}

	// Modern Web streams keep offering a resume token even after the turn is
	// complete, and a resume of a finished turn returns the same terminal state
	// with a fresh token. Follow handoffs only while they still make progress:
	// stop when the offered token repeats unchanged or when consecutive resumed
	// segments stop producing new assistant text.
	if debugWire {
		log.Printf("segment1: handoff=%v sawDone=%v", result.Handoff != nil, result.SawDone)
	}
	lastFollowed := streamHandoff{}
	for handoffs := 0; result.Handoff != nil; handoffs++ {
		next := *result.Handoff
		if handoffs >= c.streamMaxHandoffs {
			return fmt.Errorf("chatgpt stream exceeded %d handoffs", c.streamMaxHandoffs)
		}
		if next.ConversationID == lastFollowed.ConversationID && next.Token == lastFollowed.Token {
			break
		}
		resp, err := c.openResumeStream(ctx, token, cookie, accountID, baseHeaders, turnTraceID, next)
		if err != nil {
			return err
		}
		var resumedBody []byte
		if debugWire {
			resumedBody, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			_ = os.WriteFile(fmt.Sprintf("sse-resume-%02d.txt", handoffs+1), resumedBody, 0o600)
			decoder.replayArmed = true
			result, err = parseWebSSESegment(bytes.NewReader(resumedBody), decoder)
		} else {
			decoder.replayArmed = true
			result, err = parseWebSSESegment(resp.Body, decoder)
			resp.Body.Close()
		}
		if err != nil {
			return err
		}
		if debugWire {
			log.Printf("resume: nextHandoff=%v sawDone=%v", result.Handoff != nil, result.SawDone)
		}
		lastFollowed = next
	}

	return emit(decoder.completionEvent())
}

func (c *Client) openResumeStream(
	ctx context.Context,
	token, cookie, accountID string,
	baseHeaders map[string]string,
	turnTraceID string,
	handoff streamHandoff,
) (*http.Response, error) {
	if strings.TrimSpace(handoff.Token) == "" || strings.TrimSpace(handoff.ConversationID) == "" {
		return nil, fmt.Errorf("chatgpt stream handoff is missing token or conversation id")
	}

	endpoint := c.baseURL + "/backend-api/f/conversation/resume"
	for offset := 0; offset <= 2; offset++ {
		payload, err := json.Marshal(map[string]any{
			"conversation_id": handoff.ConversationID,
			"offset":          offset,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		for key, value := range baseHeaders {
			req.Header.Set(key, value)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if accountID != "" {
			req.Header.Set("ChatGPT-Account-ID", accountID)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Conduit-Token", handoff.Token)
		if turnTraceID != "" {
			req.Header.Set("X-OAI-Turn-Trace-Id", turnTraceID)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if resp.StatusCode == http.StatusUnauthorized {
				c.invalidateToken()
			}
			err := classifyUpstreamResponse(resp)
			resp.Body.Close()
			return nil, err
		}
		return resp, nil
	}
	return nil, fmt.Errorf("chatgpt stream resume was not found at offsets 0, 1, or 2")
}

// parseWebSSESegment parses one HTTP response without emitting a terminal Done.
// If the segment ends with a ChatGPT stream handoff, the caller can attach a
// resumed response to the same decoder and only emit Done after the final
// segment.
func parseWebSSESegment(r io.Reader, decoder *webSSEDecoder) (streamSegmentResult, error) {
	s := bufio.NewScanner(r)
	buf := make([]byte, 64<<10)
	s.Buffer(buf, 8<<20)
	var result streamSegmentResult
	var eventType string
	var dataBuf []byte
	var hasData bool
	var resumeToken string
	var conversationID string

	flush := func() (bool, error) {
		if !hasData {
			eventType = ""
			return false, nil
		}
		hasData = false
		payload := dataBuf
		if n := len(payload); n > 0 && payload[n-1] == '\n' {
			payload = payload[:n-1]
		}
		data := strings.TrimSpace(string(payload))
		dataBuf = dataBuf[:0]
		currentEventType := eventType
		eventType = ""
		if data == "" {
			return false, nil
		}
		if data == "[DONE]" {
			result.SawDone = true
			if resumeToken != "" && conversationID != "" {
				result.Handoff = &streamHandoff{Token: resumeToken, ConversationID: conversationID}
			}
			return true, nil
		}

		var value any
		if err := json.Unmarshal([]byte(data), &value); err != nil {
			return false, nil
		}
		obj, ok := value.(map[string]any)
		if !ok {
			return false, nil
		}
		if typ, _ := obj["type"].(string); typ == "resume_conversation_token" {
			if token, ok := obj["token"].(string); ok && strings.TrimSpace(token) != "" {
				resumeToken = strings.TrimSpace(token)
			}
			if cid, ok := obj["conversation_id"].(string); ok && strings.TrimSpace(cid) != "" {
				conversationID = strings.TrimSpace(cid)
			}
			return false, nil
		}
		if typ, _ := obj["type"].(string); typ == "stream_handoff" {
			if cid, ok := obj["conversation_id"].(string); ok && strings.TrimSpace(cid) != "" {
				conversationID = strings.TrimSpace(cid)
			}
			return false, nil
		}

		// Some resumed streams omit `event: delta` and send only p/o/v patch
		// objects. Typed objects are metadata/progress events and must never be
		// inferred as patches merely because a future schema happens to add a
		// field named `v`.
		if currentEventType == "delta" || looksLikeWebPatch(obj) {
			return false, decoder.processPatch(obj)
		}
		// The object is already decoded here; processObject avoids a second
		// full-frame json.Unmarshal.
		return false, decoder.processObject(currentEventType, obj)
	}

	for s.Scan() {
		line := s.Bytes()
		if len(line) == 0 {
			done, err := flush()
			if err != nil {
				return result, err
			}
			if done {
				return result, nil
			}
			continue
		}
		switch {
		case line[0] == ':':
			continue
		case bytes.HasPrefix(line, webSSEEventPrefix):
			eventType = strings.TrimSpace(string(line[len(webSSEEventPrefix):]))
			continue
		case bytes.HasPrefix(line, webSSEDataPrefix):
			rest := line[len(webSSEDataPrefix):]
			if len(rest) > 0 && rest[0] == ' ' {
				rest = rest[1:]
			}
			dataBuf = append(dataBuf, rest...)
			dataBuf = append(dataBuf, '\n')
			hasData = true
		}
	}
	if err := s.Err(); err != nil {
		return result, err
	}
	if hasData {
		_, err := flush()
		if err != nil {
			return result, err
		}
	}
	if resumeToken != "" && conversationID != "" {
		result.Handoff = &streamHandoff{Token: resumeToken, ConversationID: conversationID}
	}
	return result, nil
}

func looksLikeWebPatch(obj map[string]any) bool {
	if typ, ok := obj["type"].(string); ok && strings.TrimSpace(typ) != "" {
		return false
	}
	if value, ok := obj["v"].(map[string]any); ok {
		if typ, ok := value["type"].(string); ok && strings.TrimSpace(typ) != "" {
			return false
		}
		if _, hasLimits := value["limits_progress"]; hasLimits {
			return false
		}
	}
	if _, ok := obj["p"]; ok {
		return true
	}
	if _, ok := obj["o"]; ok {
		return true
	}
	_, hasValue := obj["v"]
	return hasValue
}
