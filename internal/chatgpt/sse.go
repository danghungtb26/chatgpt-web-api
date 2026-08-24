package chatgpt

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

var webSSEDoneMarker = []byte("[DONE]")

func parseWebSSE(r io.Reader, emit func(Event) error) error {
	s := bufio.NewScanner(r)
	buf := make([]byte, 64<<10)
	s.Buffer(buf, 8<<20)
	decoder := webSSEDecoder{emit: emit}
	var eventType string
	var dataBuf []byte
	var hasData bool

	flush := func() error {
		if !hasData {
			eventType = ""
			return nil
		}
		hasData = false
		payload := dataBuf
		if n := len(payload); n > 0 && payload[n-1] == '\n' {
			payload = payload[:n-1]
		}
		err := decoder.processBytes(eventType, payload)
		eventType = ""
		dataBuf = dataBuf[:0]
		return err
	}

	for s.Scan() {
		line := s.Bytes()
		if len(line) == 0 {
			if err := flush(); err != nil {
				return err
			}
			if decoder.done {
				return nil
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
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	if decoder.done {
		return nil
	}
	return emit(decoder.completionEvent())
}

var (
	webSSEEventPrefix = []byte("event:")
	webSSEDataPrefix  = []byte("data:")
)

type webSSEDecoder struct {
	emit               func(Event) error
	state              map[string]any
	lastPath           string
	lastOp             string
	textBuf            []byte
	conversationID     string
	assistantMessageID string
	resolvedModel      string
	lastLimits         string
	lastProgress       *ReasoningProgress
	toolsUsed          map[string]struct{}
	assetPointers      map[string]struct{}
	done               bool
	mirroredMessageID  string
	// turnText mirrors every byte emitted for this decoder lifetime, spanning
	// resumed segments whose regenerated message trees would otherwise defeat
	// the per-message mirror and replay whole snapshots.
	turnText []byte
	// replayBase tracks the text a resumed segment has rebuilt so far for the
	// current message. While it stays a prefix of turnText the replay only
	// re-delivers known bytes; once it diverges the remainder is new output.
	replayBase     []byte
	replayDiverged bool
	// replayArmed is set for every RESUMED segment: its appends and snapshots
	// are reconciled against the turn ledger instead of trusted blindly.
	replayArmed bool
	// Streaming appends land in partTail (and the text mirror) instead of
	// rebuilding immutable strings per token, which made decoding quadratic in
	// the reply length. They fold back into state's parts[0] whenever a
	// non-append patch needs a consistent view of the message.
	fastValid   bool
	partBase    string
	partTail    []byte
	pathScratch []string
}

func (d *webSSEDecoder) process(eventType, data string) error {
	data = strings.TrimSpace(data)
	if data == "" {
		return nil
	}
	if data == "[DONE]" {
		d.done = true
		return d.emit(d.completionEvent())
	}

	var value any
	if err := json.Unmarshal([]byte(data), &value); err != nil {
		return nil
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	return d.processObject(eventType, obj)
}

// processBytes decodes straight from a reusable buffer; encoding/json copies
// every string it keeps, so the payload may be reused afterwards.
func (d *webSSEDecoder) processBytes(eventType string, data []byte) error {
	payload := bytes.TrimSpace(data)
	if len(payload) == 0 {
		return nil
	}
	if bytes.Equal(payload, webSSEDoneMarker) {
		d.done = true
		return d.emit(d.completionEvent())
	}
	if handled, err := d.tryFastAppendFrame(payload); handled {
		return err
	}
	var value any
	if err := json.Unmarshal(payload, &value); err != nil {
		return nil
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	return d.processObject(eventType, obj)
}

var (
	fastAppendFullPrefix = []byte(`{"p":"/message/content/parts/0","o":"append","v":"`)
	fastAppendBarePrefix = []byte(`{"v":"`)
)

// tryFastAppendFrame decodes the per-token hot frame — an append to
// /message/content/parts/0 — without building any maps. It only engages once
// fastValid confirms the message shape was validated by the generic path.
func (d *webSSEDecoder) tryFastAppendFrame(payload []byte) (bool, error) {
	if !d.fastValid {
		return false, nil
	}
	var valueStart int
	switch {
	case bytes.HasPrefix(payload, fastAppendFullPrefix):
		valueStart = len(fastAppendFullPrefix)
	case bytes.HasPrefix(payload, fastAppendBarePrefix):
		if d.lastOp != "append" || d.lastPath != "/message/content/parts/0" {
			return false, nil
		}
		valueStart = len(fastAppendBarePrefix)
	default:
		return false, nil
	}
	delta, consumed, ok := scanJSONString(payload[valueStart:])
	if !ok {
		return false, nil
	}
	if rest := bytes.TrimSpace(payload[valueStart+consumed:]); len(rest) != 1 || rest[0] != '}' {
		return false, nil
	}
	if delta == "" {
		return true, nil
	}
	if d.replayArmed && len(d.turnText) > 0 {
		text, handled := d.reconcileReplay(delta)
		if text != "" {
			return true, d.emit(Event{Text: text})
		}
		return handled, nil
	}
	d.partTail = append(d.partTail, delta...)
	d.textBuf = append(d.textBuf, delta...)
	d.turnText = append(d.turnText, delta...)
	debugEmit("fast", delta)
	return true, d.emit(Event{Text: delta})
}

// scanJSONString reads a JSON string body starting just after its opening
// quote. It returns the decoded value and how many input bytes were consumed,
// including the closing quote. Invalid escapes or control bytes fail softly so
// callers can fall back to encoding/json.
func scanJSONString(b []byte) (string, int, bool) {
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == '"':
			return string(b[:i]), i + 1, true
		case c == '\\':
			return decodeEscapedJSONString(b, i)
		case c < 0x20:
			return "", 0, false
		}
	}
	return "", 0, false
}

func decodeEscapedJSONString(b []byte, backslash int) (string, int, bool) {
	out := make([]byte, 0, backslash+16)
	out = append(out, b[:backslash]...)
	i := backslash
	for i < len(b) {
		c := b[i]
		if c == '"' {
			return string(out), i + 1, true
		}
		if c < 0x20 {
			return "", 0, false
		}
		if c != '\\' {
			out = append(out, c)
			i++
			continue
		}
		if i+1 >= len(b) {
			return "", 0, false
		}
		switch b[i+1] {
		case '"':
			out = append(out, '"')
			i += 2
		case '\\':
			out = append(out, '\\')
			i += 2
		case '/':
			out = append(out, '/')
			i += 2
		case 'b':
			out = append(out, '\b')
			i += 2
		case 'f':
			out = append(out, '\f')
			i += 2
		case 'n':
			out = append(out, '\n')
			i += 2
		case 'r':
			out = append(out, '\r')
			i += 2
		case 't':
			out = append(out, '\t')
			i += 2
		case 'u':
			rune1, width, ok := decodeUnicodeEscape(b, i+2)
			if !ok {
				return "", 0, false
			}
			out = appendUTF8Rune(out, rune1)
			i += width
		default:
			return "", 0, false
		}
	}
	return "", 0, false
}

func decodeUnicodeEscape(b []byte, hexStart int) (rune, int, bool) {
	if hexStart+4 > len(b) {
		return 0, 0, false
	}
	value, ok := parseHex4(b[hexStart : hexStart+4])
	if !ok {
		return 0, 0, false
	}
	consumed := 6
	if value >= 0xD800 && value <= 0xDBFF && hexStart+10 <= len(b) && b[hexStart+4] == '\\' && b[hexStart+5] == 'u' {
		low, ok := parseHex4(b[hexStart+6 : hexStart+10])
		if ok && low >= 0xDC00 && low <= 0xDFFF {
			value = ((value - 0xD800) << 10) + (low - 0xDC00) + 0x10000
			consumed = 12
		}
	}
	return rune(value), consumed, true
}

func parseHex4(b []byte) (int, bool) {
	value := 0
	for _, c := range b {
		value <<= 4
		switch {
		case c >= '0' && c <= '9':
			value |= int(c - '0')
		case c >= 'a' && c <= 'f':
			value |= int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			value |= int(c-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

func appendUTF8Rune(out []byte, r rune) []byte {
	buf := [4]byte{}
	n := utf8.EncodeRune(buf[:], r)
	return append(out, buf[:n]...)
}

func (d *webSSEDecoder) processObject(eventType string, obj map[string]any) error {
	d.noteAssetPointers(obj)
	if err := d.emitTypedMetadata(obj); err != nil {
		return err
	}

	if eventType == "delta" {
		return d.processPatch(obj)
	}

	// Older ChatGPT Web streams exposed cumulative message snapshots without
	// an explicit event type. Keep that path for compatibility while preferring
	// the v1 patch decoder above.
	if msg, ok := obj["message"].(map[string]any); ok {
		return d.emitMessageSnapshot(msg)
	}
	return nil
}

func (d *webSSEDecoder) emitTypedMetadata(obj map[string]any) error {
	limits := featureLimitsFromEvent(obj)
	if len(limits) == 0 {
		return nil
	}
	signatureBytes, _ := json.Marshal(limits)
	signature := string(signatureBytes)
	if signature == d.lastLimits {
		return nil
	}
	d.lastLimits = signature
	return d.emit(Event{Limits: limits})
}

func featureLimitsFromEvent(event map[string]any) []FeatureLimit {
	// Delta frames never carry limits; probe the three candidate locations
	// cheaply before allocating anything.
	if !mayCarryFeatureLimits(event) {
		v, _ := event["v"].(map[string]any)
		cdm, _ := event["conversation_detail_metadata"].(map[string]any)
		if !mayCarryFeatureLimits(v) && !mayCarryFeatureLimits(cdm) {
			return nil
		}
	}

	candidates := make([]map[string]any, 0, 3)
	appendCandidate := func(value any) {
		candidate, ok := value.(map[string]any)
		if !ok {
			return
		}
		typ, _ := candidate["type"].(string)
		_, hasLimits := candidate["limits_progress"]
		if typ == "conversation_detail_metadata" || hasLimits {
			candidates = append(candidates, candidate)
		}
	}
	appendCandidate(event)
	appendCandidate(event["v"])
	appendCandidate(event["conversation_detail_metadata"])

	seen := make(map[string]struct{})
	limits := make([]FeatureLimit, 0)
	for _, candidate := range candidates {
		entries, ok := candidate["limits_progress"].([]any)
		if !ok {
			continue
		}
		for _, raw := range entries {
			entry, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			featureName, _ := entry["feature_name"].(string)
			featureName = strings.TrimSpace(featureName)
			remaining, ok := entry["remaining"].(float64)
			if featureName == "" || !ok || math.IsNaN(remaining) || math.IsInf(remaining, 0) {
				continue
			}
			if _, exists := seen[featureName]; exists {
				continue
			}
			seen[featureName] = struct{}{}
			resetAfter, _ := entry["reset_after"].(string)
			limits = append(limits, FeatureLimit{
				FeatureName: featureName,
				Remaining:   remaining,
				ResetAfter:  strings.TrimSpace(resetAfter),
			})
		}
	}
	return limits
}

func mayCarryFeatureLimits(candidate map[string]any) bool {
	if candidate == nil {
		return false
	}
	if _, ok := candidate["limits_progress"]; ok {
		return true
	}
	typ, _ := candidate["type"].(string)
	return typ == "conversation_detail_metadata"
}

func (d *webSSEDecoder) processPatch(obj map[string]any) error {
	d.noteAssetPointers(obj)
	path, hasPath := obj["p"].(string)
	op, hasOp := obj["o"].(string)
	if hasPath || hasOp {
		if !hasPath {
			path = ""
		}
		if !hasOp || op == "" {
			op = "add"
		}
		d.lastPath = path
		d.lastOp = op
	} else {
		if d.lastPath == "" && d.lastOp == "" {
			return nil
		}
		path = d.lastPath
		op = d.lastOp
		if op == "" {
			op = "append"
		}
	}

	patchValue := obj["v"]
	if path == "" && op == "add" {
		root, ok := patchValue.(map[string]any)
		if !ok {
			d.state = map[string]any{}
			d.resetStreamedText("")
			return nil
		}
		// The freshly decoded event tree is owned solely by the decoder, so it
		// can become the state directly without a deep copy.
		d.state = root
		var messageID string
		if msg, ok := root["message"].(map[string]any); ok {
			messageID, _ = msg["id"].(string)
		}
		d.resetStreamedText(messageID)
		return d.emitCurrentAssistantDelta()
	}
	if d.state == nil {
		d.state = map[string]any{}
	}
	// Appending one string token to /message/content/parts/0 is the per-token
	// hot path of every streamed reply: grow the buffered tail and emit exactly
	// that suffix as the delta.
	if op == "append" && path == "/message/content/parts/0" {
		if delta, ok := d.fastAppendPart(patchValue); ok {
			if delta == "" {
				return nil
			}
			return d.emit(Event{Text: delta})
		}
	}
	d.flushStreamingPart()
	d.applyWebPatch(d.state, path, op, patchValue)
	return d.emitCurrentAssistantDelta()
}

// resetStreamedText drops the streamed-text mirror when the decoder switches
// to a different message. Repeated cumulative snapshots of the SAME message
// (the modern root-add stream shape) must keep the mirror so already-streamed
// tokens are not emitted twice.
func (d *webSSEDecoder) resetStreamedText(messageID string) {
	d.fastValid = false
	if messageID != "" && messageID == d.mirroredMessageID {
		return
	}
	d.mirroredMessageID = messageID
	d.textBuf = d.textBuf[:0]
	d.replayBase = d.replayBase[:0]
	d.replayDiverged = false
}

// flushStreamingPart folds buffered streaming appends back into parts[0] so
// generic patch application sees the true current value.
func (d *webSSEDecoder) flushStreamingPart() {
	if !d.fastValid {
		return
	}
	d.fastValid = false
	msg, ok := d.state["message"].(map[string]any)
	if !ok {
		return
	}
	content, ok := msg["content"].(map[string]any)
	if !ok {
		return
	}
	parts, ok := content["parts"].([]any)
	if !ok || len(parts) == 0 {
		return
	}
	if _, isString := parts[0].(string); isString {
		parts[0] = d.partBase + string(d.partTail)
	}
	d.partTail = d.partTail[:0]
}

// fastAppendPart applies an append patch to parts[0] when the part is a plain
// string in a visible assistant message — the shape of ordinary text streams —
// buffering the appended text and reporting it. Any other shape returns
// ok=false so the caller falls back to the generic patch machinery.
// reconcileReplay absorbs or splits a text delta from an armed resumed
// segment. While the segment's rebuild stays a prefix of the turn ledger it
// only re-delivers known bytes and is absorbed; once it crosses the delivered
// boundary the new tail is emitted, and a rebuild that differs outright is
// treated as regenerated output and passed through.
func (d *webSSEDecoder) reconcileReplay(delta string) (string, bool) {
	d.replayBase = append(d.replayBase, delta...)
	if !d.replayDiverged {
		if len(d.turnText) >= len(d.replayBase) && bytes.Equal(d.turnText[:len(d.replayBase)], d.replayBase) {
			d.textBuf = append(d.textBuf, delta...)
			d.partTail = append(d.partTail, delta...)
			debugEmit("replay-absorbed", delta)
			return "", true
		}
		common := commonPrefixLen(d.replayBase, d.turnText)
		d.replayDiverged = true
		if common == len(d.turnText) && common < len(d.replayBase) {
			newTail := string(d.replayBase[common:])
			d.textBuf = append(d.textBuf, delta...)
			d.partTail = append(d.partTail, delta...)
			d.turnText = append(d.turnText, newTail...)
			debugEmit("replay-tail", newTail)
			return newTail, true
		}
		// Diverged before the delivered boundary: a regeneration, not a
		// continuation. Emit onward from here.
	}
	d.textBuf = append(d.textBuf, delta...)
	d.partTail = append(d.partTail, delta...)
	d.turnText = append(d.turnText, delta...)
	debugEmit("replay-new", delta)
	return delta, true
}

func (d *webSSEDecoder) fastAppendPart(value any) (string, bool) {
	delta, ok := value.(string)
	if !ok || delta == "" {
		return "", false
	}
	msg, ok := d.state["message"].(map[string]any)
	if !ok || !messageIsUserVisibleAssistant(msg) {
		return "", false
	}
	content, ok := msg["content"].(map[string]any)
	if !ok {
		return "", false
	}
	// messageText prefers a non-empty content.text over parts; in that shape
	// appending to parts[0] must not produce a delta.
	if text, ok := content["text"].(string); ok && text != "" {
		return "", false
	}
	parts, ok := content["parts"].([]any)
	if !ok || len(parts) == 0 {
		return "", false
	}
	if !d.fastValid {
		base, ok := parts[0].(string)
		if !ok {
			return "", false
		}
		d.partBase = base
		d.partTail = d.partTail[:0]
		d.fastValid = true
	}
	// Replayed-segment reconciliation: resumed segments rebuild messages from
	// scratch, so their appends are reconciled against the turn ledger.
	if d.replayArmed && len(d.turnText) > 0 {
		text, handled := d.reconcileReplay(delta)
		return text, handled
	}
	// Continuity check: this message's accumulated text must extend exactly
	// what the turn already streamed. A regenerated or replayed tree restarts
	// from scratch, so its appends do not continue the ledger tail and are
	// absorbed silently instead of duplicating output.
	if len(d.turnText) > 0 && !bytes.HasSuffix(d.turnText, d.textBuf) {
		d.textBuf = append(d.textBuf, delta...)
		d.partTail = append(d.partTail, delta...)
		debugEmit("fastappend-absorbed", delta)
		return "", true
	}
	d.partTail = append(d.partTail, delta...)
	d.textBuf = append(d.textBuf, delta...)
	d.turnText = append(d.turnText, delta...)
	debugEmit("fastappend", delta)
	return delta, true
}

func (d *webSSEDecoder) emitMessageSnapshot(msg map[string]any) error {
	if err := d.emitToolUsage(msg); err != nil {
		return err
	}
	if messageRole(msg) == "assistant" {
		if err := d.emitReasoningProgress(msg); err != nil {
			return err
		}
	}
	if !messageIsUserVisibleAssistant(msg) {
		return nil
	}
	text := messageText(msg)
	return d.emitTextDelta(text)
}

func (d *webSSEDecoder) emitCurrentAssistantDelta() error {
	if d.state == nil {
		return nil
	}
	msg, ok := d.state["message"].(map[string]any)
	if !ok {
		return nil
	}
	if err := d.emitToolUsage(msg); err != nil {
		return err
	}
	if messageRole(msg) != "assistant" {
		return nil
	}
	if err := d.emitReasoningProgress(msg); err != nil {
		return err
	}
	if !messageIsUserVisibleAssistant(msg) {
		return nil
	}
	if err := d.emitCurrentMetadata(msg); err != nil {
		return err
	}
	return d.emitTextDelta(messageText(msg))
}

func (d *webSSEDecoder) emitToolUsage(msg map[string]any) error {
	name := messageToolName(msg)
	if name == "" {
		return nil
	}
	if d.toolsUsed == nil {
		d.toolsUsed = make(map[string]struct{})
	}
	if _, exists := d.toolsUsed[name]; exists {
		return nil
	}
	d.toolsUsed[name] = struct{}{}
	return d.emit(Event{ToolUsed: name})
}

// noteAssetPointers records generated-media references found anywhere in a
// decoded frame (asset_pointer / watermarked_asset_pointer /
// asset_pointer_link values), mirroring what the official frontend collects.
func (d *webSSEDecoder) noteAssetPointers(value any) {
	if value == nil {
		return
	}
	collectAssetPointers(value, d, 0)
}

const maxAssetPointerScanDepth = 12

func collectAssetPointers(value any, d *webSSEDecoder, depth int) {
	if depth > maxAssetPointerScanDepth {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if s, ok := child.(string); ok && len(s) <= 4096 {
				switch key {
				case "asset_pointer", "watermarked_asset_pointer", "asset_pointer_link":
					if d.assetPointers == nil {
						d.assetPointers = make(map[string]struct{})
					}
					d.assetPointers[s] = struct{}{}
				case "conversation_id":
					// Capture from any frame shape; some image/tool turns never
					// route the identifier through the metadata emitter.
					if len(s) >= 8 && len(s) <= 128 && isWebID(s) && d.conversationID == "" {
						d.conversationID = s
					}
				}
			}
			if isPointerScanContainer(child) {
				collectAssetPointers(child, d, depth+1)
			}
		}
	case []any:
		for _, item := range typed {
			if isPointerScanContainer(item) {
				collectAssetPointers(item, d, depth+1)
			}
		}
	}
}

// isWebID matches the conversation/message identifier alphabet used upstream.
func isWebID(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func isPointerScanContainer(value any) bool {
	switch value.(type) {
	case map[string]any, []any:
		return true
	default:
		return false
	}
}

// pointerSnapshot returns every observed asset pointer in stable order.
func (d *webSSEDecoder) pointerSnapshot() []string {
	if len(d.assetPointers) == 0 {
		return nil
	}
	out := make([]string, 0, len(d.assetPointers))
	for pointer := range d.assetPointers {
		out = append(out, pointer)
	}
	sort.Strings(out)
	return out
}

// completionEvent builds the terminal Done event with everything learned
// during the turn so consumers never need decoder internals.
func (d *webSSEDecoder) completionEvent() Event {
	event := Event{
		Done:               true,
		ConversationID:     d.conversationID,
		AssistantMessageID: d.assistantMessageID,
		ResolvedModel:      d.resolvedModel,
		AssetPointers:      d.pointerSnapshot(),
	}
	return event
}

func messageToolName(msg map[string]any) string {
	author, _ := msg["author"].(map[string]any)
	role, _ := author["role"].(string)
	role = strings.ToLower(strings.TrimSpace(role))

	if role == "assistant" {
		if recipient, ok := msg["recipient"].(string); ok {
			recipient = strings.TrimSpace(recipient)
			if recipient != "" && !strings.EqualFold(recipient, "all") {
				return normalizeToolName(recipient)
			}
		}
	}
	if role == "tool" {
		if name, ok := author["name"].(string); ok {
			if normalized := normalizeToolName(name); normalized != "" {
				return normalized
			}
		}
	}

	metadata, _ := msg["metadata"].(map[string]any)
	if metadata != nil {
		if ste, ok := metadata["server_ste_metadata"].(map[string]any); ok {
			if invoked, exists := ste["tool_invoked"].(bool); !exists || invoked {
				if name, ok := ste["tool_name"].(string); ok {
					return normalizeToolName(name)
				}
			}
		}
		if name, ok := metadata["tool_name"].(string); ok {
			return normalizeToolName(name)
		}
	}
	return ""
}

func normalizeToolName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == "all" || name == "tool" {
		return ""
	}
	if strings.Contains(name, "python") || strings.Contains(name, "caas") {
		return "python"
	}
	if strings.Contains(name, "file_search") || strings.Contains(name, "filesearch") {
		return "file_search"
	}
	if strings.Contains(name, "web.run") || strings.Contains(name, "web_search") || strings.Contains(name, "websearch") {
		return "web_search"
	}
	if len(name) > 64 {
		name = name[:64]
	}
	var out strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
			out.WriteRune(r)
		}
	}
	return strings.Trim(out.String(), ".-_")
}

func (d *webSSEDecoder) emitCurrentMetadata(msg map[string]any) error {
	ev := Event{}
	if conversationID, ok := d.state["conversation_id"].(string); ok && conversationID != "" && conversationID != d.conversationID {
		d.conversationID = conversationID
		ev.ConversationID = conversationID
	}
	if messageID, ok := msg["id"].(string); ok && messageID != "" && messageID != d.assistantMessageID {
		d.assistantMessageID = messageID
		ev.AssistantMessageID = messageID
	}
	if metadata, ok := msg["metadata"].(map[string]any); ok {
		resolved := firstNonEmptyString(metadata, "resolved_model_slug", "model_slug")
		if resolved != "" && resolved != d.resolvedModel {
			d.resolvedModel = resolved
			ev.ResolvedModel = resolved
		}
	}
	if ev.ConversationID == "" && ev.AssistantMessageID == "" && ev.ResolvedModel == "" {
		return nil
	}
	return d.emit(ev)
}

func (d *webSSEDecoder) emitReasoningProgress(msg map[string]any) error {
	metadata, ok := msg["metadata"].(map[string]any)
	if !ok {
		return nil
	}
	if !metadataMayCarryProgress(metadata) {
		return nil
	}
	progress := reasoningProgressFromMetadata(metadata)
	if progress == nil {
		return nil
	}
	if reasoningProgressEqual(d.lastProgress, progress) {
		return nil
	}
	d.lastProgress = progress
	return d.emit(Event{Progress: progress})
}

var reasoningProgressKeys = [...]string{
	"pro_progress",
	"initial_text",
	"finished_text",
	"finished_duration_sec",
	"thinking_effort",
}

func metadataMayCarryProgress(metadata map[string]any) bool {
	for _, key := range reasoningProgressKeys {
		if _, found := metadata[key]; found {
			return true
		}
	}
	return false
}

func reasoningProgressEqual(a, b *ReasoningProgress) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return finitePtrEqual(a.Percent, b.Percent) &&
		a.InitialText == b.InitialText &&
		a.FinishedText == b.FinishedText &&
		finitePtrEqual(a.FinishedDurationSec, b.FinishedDurationSec) &&
		a.ThinkingEffort == b.ThinkingEffort
}

func finitePtrEqual(a, b *float64) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func reasoningProgressFromMetadata(metadata map[string]any) *ReasoningProgress {
	progress := ReasoningProgress{}
	hasValue := false
	if value, ok := finiteNumber(metadata["pro_progress"]); ok && value >= 0 && value <= 100 {
		progress.Percent = &value
		hasValue = true
	}
	progress.InitialText = firstNonEmptyString(metadata, "initial_text")
	if progress.InitialText != "" {
		hasValue = true
	}
	progress.FinishedText = firstNonEmptyString(metadata, "finished_text")
	if progress.FinishedText != "" {
		hasValue = true
	}
	if value, ok := finiteNumber(metadata["finished_duration_sec"]); ok && value >= 0 {
		progress.FinishedDurationSec = &value
		hasValue = true
	}
	progress.ThinkingEffort = firstNonEmptyString(metadata, "thinking_effort")
	if progress.ThinkingEffort != "" {
		hasValue = true
	}
	if !hasValue {
		return nil
	}
	return &progress
}

func finiteNumber(value any) (float64, bool) {
	number, ok := value.(float64)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func firstNonEmptyString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (d *webSSEDecoder) emitTextDelta(text string) error {
	if text == "" {
		return nil
	}
	// Armed resumed segments reconcile cumulative snapshots against the turn
	// ledger: fully delivered replays vanish, extensions emit only their tail.
	if d.replayArmed && len(d.turnText) > 0 {
		candidate := []byte(text)
		if len(candidate) >= len(d.replayBase) && (len(d.replayBase) == 0 || bytes.HasPrefix(candidate, d.replayBase)) {
			d.replayBase = append(d.replayBase[:0], candidate...)
		}
		if len(d.turnText) >= len(candidate) && bytes.Equal(d.turnText[:len(candidate)], candidate) {
			d.textBuf = append(d.textBuf[:0], candidate...)
			debugEmit("replay-snap-absorbed", "")
			return nil
		}
		if bytes.HasPrefix(candidate, d.turnText) && len(candidate) > len(d.turnText) {
			newText := text[len(d.turnText):]
			d.textBuf = append(d.textBuf[:0], candidate...)
			d.turnText = append(d.turnText, newText...)
			d.replayDiverged = true
			debugEmit("replay-snap-tail", newText)
			return d.emit(Event{Text: string(newText)})
		}
		d.replayDiverged = true
	}
	// A resumed or regenerated message tree may replay a finished answer with
	// trivial drift (markdown normalization, punctuation). Anything whose body
	// was already streamed this turn is a replay, never fresh output.
	if replayed := d.turnReplay(text); replayed {
		d.textBuf = append(d.textBuf[:0], text...)
		return nil
	}
	// textBuf mirrors the full text emitted so far; the []byte->string
	// comparison below does not allocate.
	if len(text) >= len(d.textBuf) && text[:len(d.textBuf)] == string(d.textBuf) {
		delta := text[len(d.textBuf):]
		d.textBuf = append(d.textBuf[:0], text...)
		if delta != "" {
			d.turnText = append(d.turnText, delta...)
			debugEmit("prefix", delta)
			return d.emit(Event{Text: delta})
		}
		return nil
	}

	// Modern streams periodically resend a cumulative snapshot whose bytes can
	// drift trivially from the appended tokens (markdown normalization, trailing
	// whitespace). Re-emitting those near-identical snapshots would duplicate the
	// whole answer for callers, so treat a mostly-overlapping snapshot as a
	// refresh instead of a replacement.
	if commonPrefixLen([]byte(text), d.textBuf)*5 >= len(text)*4 {
		d.textBuf = append(d.textBuf[:0], text...)
		return nil
	}

	// A replace operation can theoretically rewrite already streamed text.
	// OpenAI-style deltas cannot retract prior bytes, so reset our snapshot and
	// emit the new value rather than silently dropping the upstream content.
	d.textBuf = append(d.textBuf[:0], text...)
	d.turnText = append(d.turnText, text...)
	debugEmit("replace", text)
	return d.emit(Event{Text: text})
}

func commonPrefixLen(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func messageRole(msg map[string]any) string {
	author, _ := msg["author"].(map[string]any)
	role, _ := author["role"].(string)
	return role
}

func messageIsUserVisibleAssistant(msg map[string]any) bool {
	if messageRole(msg) != "assistant" {
		return false
	}
	if recipient, ok := msg["recipient"].(string); ok {
		recipient = strings.TrimSpace(recipient)
		if recipient != "" && recipient != "all" {
			return false
		}
	}
	if metadata, ok := msg["metadata"].(map[string]any); ok {
		if hidden, ok := metadata["is_visually_hidden_from_conversation"].(bool); ok && hidden {
			return false
		}
	}
	return true
}

func messageText(msg map[string]any) string {
	content, _ := msg["content"].(map[string]any)
	if content == nil {
		return ""
	}
	if text, ok := content["text"].(string); ok && text != "" {
		return text
	}
	parts, _ := content["parts"].([]any)
	// The dominant streaming shape is exactly one cumulative string part;
	// skip the Builder rebuild for it.
	if len(parts) == 1 {
		if only, ok := parts[0].(string); ok {
			return only
		}
	}
	var out strings.Builder
	for _, part := range parts {
		switch p := part.(type) {
		case string:
			out.WriteString(p)
		case map[string]any:
			if text, ok := p["text"].(string); ok {
				out.WriteString(text)
			}
		}
	}
	return out.String()
}

func (d *webSSEDecoder) applyWebPatch(state map[string]any, path, op string, value any) {
	if state == nil {
		return
	}
	if op == "patch" {
		items, _ := value.([]any)
		for _, item := range items {
			sub, ok := item.(map[string]any)
			if !ok {
				continue
			}
			p, _ := sub["p"].(string)
			o, _ := sub["o"].(string)
			if o == "" {
				o = "add"
			}
			d.applyWebPatch(state, p, o, sub["v"])
		}
		return
	}

	parts := d.jsonPointerParts(path)
	if len(parts) == 0 {
		if op == "add" || op == "replace" {
			if root, ok := value.(map[string]any); ok {
				for key := range state {
					delete(state, key)
				}
				for key, v := range root {
					state[key] = cloneJSONValue(v)
				}
			}
		}
		return
	}
	applyWebPatchPath(state, parts, op, value)
}

func applyWebPatchPath(current any, parts []string, op string, value any) any {
	if len(parts) == 0 {
		return current
	}
	leaf := parts[0]
	if len(parts) == 1 {
		switch node := current.(type) {
		case map[string]any:
			switch op {
			case "remove":
				delete(node, leaf)
			case "append":
				node[leaf] = appendPatchValue(node[leaf], value)
			case "add", "replace":
				node[leaf] = cloneJSONValue(value)
			}
			return node
		case []any:
			idx, ok := parseIndex(leaf, len(node), op == "add" || op == "append")
			if !ok {
				return node
			}
			switch op {
			case "remove":
				if idx < len(node) {
					return append(node[:idx], node[idx+1:]...)
				}
			case "append":
				if idx < len(node) {
					node[idx] = appendPatchValue(node[idx], value)
					return node
				}
				return append(node, cloneJSONValue(value))
			case "add":
				if idx == len(node) {
					return append(node, cloneJSONValue(value))
				}
				node[idx] = cloneJSONValue(value)
			case "replace":
				if idx < len(node) {
					node[idx] = cloneJSONValue(value)
				}
			}
			return node
		default:
			return current
		}
	}

	switch node := current.(type) {
	case map[string]any:
		child, ok := node[leaf]
		if !ok || child == nil {
			child = map[string]any{}
		}
		node[leaf] = applyWebPatchPath(child, parts[1:], op, value)
		return node
	case []any:
		idx, ok := parseIndex(leaf, len(node), false)
		if !ok {
			return node
		}
		node[idx] = applyWebPatchPath(node[idx], parts[1:], op, value)
		return node
	default:
		return current
	}
}

func appendPatchValue(existing, value any) any {
	switch current := existing.(type) {
	case string:
		if suffix, ok := value.(string); ok {
			return current + suffix
		}
	case []any:
		return append(current, cloneJSONValue(value))
	case map[string]any:
		if patch, ok := value.(map[string]any); ok {
			for key, v := range patch {
				current[key] = cloneJSONValue(v)
			}
			return current
		}
	}
	return cloneJSONValue(value)
}

// jsonPointerParts splits a JSON-pointer path into the decoder's scratch
// slice. The result is only valid until the next call, which is fine because
// applyWebPatchPath consumes it before returning.
func (d *webSSEDecoder) jsonPointerParts(path string) []string {
	if path == "" {
		return nil
	}
	parts := d.pathScratch[:0]
	for len(path) > 0 {
		segment := path
		if i := strings.IndexByte(path, '/'); i >= 0 {
			segment, path = path[:i], path[i+1:]
		} else {
			path = ""
		}
		if segment == "" {
			continue
		}
		segment = strings.ReplaceAll(segment, "~1", "/")
		segment = strings.ReplaceAll(segment, "~0", "~")
		parts = append(parts, segment)
	}
	d.pathScratch = parts
	return parts
}

func parseIndex(segment string, length int, allowEnd bool) (int, bool) {
	if segment == "-" && allowEnd {
		return length, true
	}
	idx, err := strconv.Atoi(segment)
	if err != nil || idx < 0 {
		return 0, false
	}
	if idx < length || (allowEnd && idx == length) {
		return idx, true
	}
	return 0, false
}

func cloneJSONMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = cloneJSONValue(value)
	}
	return out
}

func cloneJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return cloneJSONMap(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = cloneJSONValue(v[i])
		}
		return out
	default:
		return v
	}
}

func debugEmit(source, text string) {
	if os.Getenv("GPTWEB_DEBUG_WIRE") != "1" {
		return
	}
	log.Printf("EMIT[%s] %q", source, text)
}

// turnReplay reports whether text substantially duplicates what this decoder
// already emitted. Replays compare against the leading portion of the candidate
// so small tail differences (trailing punctuation, whitespace) cannot defeat
// the guard, while genuinely new content — which shares no long run with the
// ledger — passes.
func (d *webSSEDecoder) turnReplay(text string) bool {
	if len(d.turnText) == 0 || len(text) < 64 {
		return false
	}
	window := d.turnText
	if maxWindow := len(text) * 4; len(window) > maxWindow {
		window = window[len(window)-maxWindow:]
	}
	windowWords := wordSet(window)
	if len(windowWords) == 0 {
		return false
	}
	total := 0
	hits := 0
	start := 0
	for i := 0; i <= len(text); i++ {
		if i == len(text) || !isWordByte(text[i]) {
			if i > start {
				total++
				if windowWords[string(text[start:i])] {
					hits++
				}
			}
			start = i + 1
		}
	}
	if total < 8 {
		return false
	}
	return hits*5 >= total*4
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b >= 0x80
}

func wordSet(text []byte) map[string]bool {
	out := make(map[string]bool, 64)
	start := 0
	for i := 0; i <= len(text); i++ {
		if i == len(text) || !isWordByte(text[i]) {
			if i > start {
				out[strings.ToLower(string(text[start:i]))] = true
			}
			start = i + 1
		}
	}
	return out
}
