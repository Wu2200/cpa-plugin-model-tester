package plugin

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	managementBase = "/v0/management/plugins/" + PluginID
	resourceBase   = "/v0/resource/plugins/" + PluginID
	resourceUIPath = "/ui"

	routeCredentials = "/credentials"
	routeTest        = "/test"

	maxRawResponseBytes = 32 * 1024
)

type HostCaller func(method string, payload any) (json.RawMessage, error)

type App struct {
	mu         sync.RWMutex
	hostCaller HostCaller
}

func NewApp() *App {
	return &App{}
}

func (a *App) SetHostCaller(caller HostCaller) {
	a.mu.Lock()
	a.hostCaller = caller
	a.mu.Unlock()
}

func (a *App) currentHostCaller() HostCaller {
	a.mu.RLock()
	caller := a.hostCaller
	a.mu.RUnlock()
	return caller
}

func (a *App) Shutdown() {}

func (a *App) HandleMethod(method string, request []byte) (response []byte, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			response = nil
			err = fmt.Errorf("plugin call %s panicked: %v", method, recovered)
		}
	}()
	_ = request
	switch method {
	case MethodPluginRegister, MethodPluginReconfigure:
		return OKEnvelope(a.registration())
	case MethodManagementRegister:
		return OKEnvelope(managementRegistration())
	case MethodManagementHandle:
		return a.handleManagement(request)
	default:
		return ErrorEnvelope("unknown_method", "unsupported plugin method: "+method, http.StatusNotFound), nil
	}
}

func (a *App) registration() Registration {
	return Registration{
		SchemaVersion: SchemaVersion,
		Metadata: Metadata{
			Name:             PluginName,
			Version:          Version,
			Author:           Author,
			GitHubRepository: GitHubRepository,
			Logo:             pluginLogo,
			ConfigFields:     []ConfigField{},
		},
		Capabilities: Capabilities{
			ManagementAPI: true,
		},
	}
}

func managementRegistration() ManagementRegistrationResponse {
	return ManagementRegistrationResponse{
		Routes: []ManagementRoute{
			{
				Method:      http.MethodGet,
				Path:        managementBase + routeCredentials,
				Description: "List credentials and their registered models",
			},
			{
				Method:      http.MethodPost,
				Path:        managementBase + routeTest,
				Description: "Execute a model test pinned to a selected credential",
			},
		},
		Resources: []ResourceRoute{
			{
				Path:        resourceBase + resourceUIPath,
				Menu:        MenuLabel,
				Description: MenuDescription,
			},
		},
	}
}

func (a *App) handleManagement(raw []byte) ([]byte, error) {
	var req ManagementRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("parse management request: %w", err)
		}
	}
	path := strings.TrimRight(req.Path, "/")
	if path == "" {
		path = req.Path
	}

	if req.Method == http.MethodGet && path == resourceBase+resourceUIPath {
		return OKEnvelope(ManagementResponse{
			StatusCode: http.StatusOK,
			Headers: http.Header{
				"Content-Type":           []string{"text/html; charset=utf-8"},
				"Cache-Control":          []string{"private, no-store"},
				"Pragma":                 []string{"no-cache"},
				"Referrer-Policy":        []string{"no-referrer"},
				"X-Content-Type-Options": []string{"nosniff"},
				"Content-Security-Policy": []string{
					"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'",
				},
			},
			Body: uiHTML,
		})
	}

	switch {
	case req.Method == http.MethodGet && path == managementBase+routeCredentials:
		return OKEnvelope(a.listCredentials())
	case req.Method == http.MethodPost && path == managementBase+routeTest:
		return OKEnvelope(a.testModel(req))
	default:
		return OKEnvelope(jsonError(http.StatusNotFound, "not_found", "management route not found: "+req.Method+" "+req.Path))
	}
}

type credentialItem struct {
	ID          string   `json:"id"`
	AuthIndex   string   `json:"auth_index"`
	Provider    string   `json:"provider"`
	DisplayName string   `json:"display_name"`
	Name        string   `json:"name,omitempty"`
	Label       string   `json:"label,omitempty"`
	Email       string   `json:"email,omitempty"`
	Account     string   `json:"account,omitempty"`
	Note        string   `json:"note,omitempty"`
	Status      string   `json:"status,omitempty"`
	Disabled    bool     `json:"disabled"`
	Unavailable bool     `json:"unavailable"`
	Models      []string `json:"models"`
}

func (a *App) listCredentials() ManagementResponse {
	caller := a.currentHostCaller()
	if caller == nil {
		return jsonError(http.StatusServiceUnavailable, "host_unavailable", "host caller is not initialized")
	}

	rawModels, errModels := caller(MethodHostAuthModels, map[string]any{})
	if errModels != nil {
		return jsonError(http.StatusBadGateway, "host_error", "failed to query credential models: "+errModels.Error())
	}
	var modelsResp HostAuthModelsResponse
	if err := json.Unmarshal(rawModels, &modelsResp); err != nil {
		return jsonError(http.StatusBadGateway, "decode_error", "failed to decode credential models: "+err.Error())
	}

	byAuthIndex := make(map[string]HostAuthFileEntry)
	byID := make(map[string]HostAuthFileEntry)
	if rawFiles, errFiles := caller(MethodHostAuthList, map[string]any{}); errFiles == nil {
		var filesResp HostAuthListResponse
		if json.Unmarshal(rawFiles, &filesResp) == nil {
			for _, f := range filesResp.Files {
				if f.AuthIndex != "" {
					byAuthIndex[f.AuthIndex] = f
				}
				if f.ID != "" {
					byID[f.ID] = f
				}
			}
		}
	}

	items := make([]credentialItem, 0, len(modelsResp.Credentials))
	for _, cred := range modelsResp.Credentials {
		meta, ok := byAuthIndex[cred.AuthIndex]
		if !ok && cred.ID != "" {
			meta, ok = byID[cred.ID]
		}
		provider := strings.TrimSpace(cmp.Or(cred.Provider, meta.Provider, meta.Type))
		displayName := buildDisplayName(cred, meta, ok)
		models := uniqueSortedModels(cred.Models)
		item := credentialItem{
			ID:          cred.ID,
			AuthIndex:   cred.AuthIndex,
			Provider:    provider,
			DisplayName: displayName,
			Models:      models,
		}
		if ok {
			item.Name = meta.Name
			item.Label = meta.Label
			item.Email = meta.Email
			item.Account = meta.Account
			item.Note = meta.Note
			item.Status = meta.Status
			item.Disabled = meta.Disabled
			item.Unavailable = meta.Unavailable
		}
		items = append(items, item)
	}

	sort.Slice(items, func(i, j int) bool {
		pi := strings.ToLower(items[i].Provider)
		pj := strings.ToLower(items[j].Provider)
		if pi != pj {
			return pi < pj
		}
		di := strings.ToLower(items[i].DisplayName)
		dj := strings.ToLower(items[j].DisplayName)
		if di != dj {
			return di < dj
		}
		return items[i].ID < items[j].ID
	})

	return jsonResponse(http.StatusOK, map[string]any{"credentials": items})
}

func buildDisplayName(cred HostAuthModels, meta HostAuthFileEntry, hasMeta bool) string {
	if hasMeta {
		if v := strings.TrimSpace(meta.Note); v != "" {
			return v
		}
		if v := strings.TrimSpace(meta.Email); v != "" {
			return v
		}
		if v := strings.TrimSpace(meta.Account); v != "" {
			return v
		}
		if v := strings.TrimSpace(meta.Label); v != "" && !strings.EqualFold(v, cred.Provider) {
			return v
		}
		if v := strings.TrimSpace(meta.Name); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(cred.ID); v != "" {
		return v
	}
	return strings.TrimSpace(cred.AuthIndex)
}

func uniqueSortedModels(models []string) []string {
	if len(models) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, m := range models {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.SortFunc(out, func(a, b string) int {
		if c := compareNaturalFold(b, a); c != 0 {
			return c
		}
		return strings.Compare(b, a)
	})
	return out
}

func compareNaturalFold(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ca, cb := a[ia], b[ib]
		if isASCIIDigit(ca) && isASCIIDigit(cb) {
			ja := ia + 1
			for ja < len(a) && isASCIIDigit(a[ja]) {
				ja++
			}
			jb := ib + 1
			for jb < len(b) && isASCIIDigit(b[jb]) {
				jb++
			}
			da, db := a[ia:ja], b[ib:jb]
			ta, tb := strings.TrimLeft(da, "0"), strings.TrimLeft(db, "0")
			if c := cmp.Compare(len(ta), len(tb)); c != 0 {
				return c
			}
			if c := strings.Compare(ta, tb); c != 0 {
				return c
			}
			if c := cmp.Compare(len(da), len(db)); c != 0 {
				return c
			}
			ia, ib = ja, jb
			continue
		}
		la, lb := toLowerASCII(ca), toLowerASCII(cb)
		if la != lb {
			return cmp.Compare(la, lb)
		}
		ia++
		ib++
	}
	return cmp.Compare(len(a)-ia, len(b)-ib)
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

type testModelRequest struct {
	AuthID    string `json:"auth_id"`
	Model     string `json:"model"`
	Prompt    string `json:"prompt"`
	Stream    bool   `json:"stream"`
	MaxTokens int    `json:"max_tokens,omitempty"`
}

type testModelResult struct {
	OK            bool   `json:"ok"`
	StatusCode    int    `json:"status_code"`
	LatencyMS     int64  `json:"latency_ms"`
	TTFTMS        *int64 `json:"ttft_ms,omitempty"`
	AuthID        string `json:"auth_id"`
	Model         string `json:"model"`
	ResponseModel string `json:"response_model,omitempty"`
	Stream        bool   `json:"stream"`
	Reply         string `json:"reply,omitempty"`
	Reasoning     string `json:"reasoning,omitempty"`
	Usage         any    `json:"usage,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	Error         string `json:"error,omitempty"`
	RawResponse   string `json:"raw_response,omitempty"`
}

func (a *App) testModel(req ManagementRequest) ManagementResponse {
	caller := a.currentHostCaller()
	if caller == nil {
		return jsonError(http.StatusServiceUnavailable, "host_unavailable", "host caller is not initialized")
	}

	var body testModelRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return jsonError(http.StatusBadRequest, "invalid_request", "invalid JSON request body")
	}
	authID := strings.TrimSpace(body.AuthID)
	model := strings.TrimSpace(body.Model)
	if authID == "" {
		return jsonError(http.StatusBadRequest, "invalid_request", "auth_id is required")
	}
	if model == "" {
		return jsonError(http.StatusBadRequest, "invalid_request", "model is required")
	}
	if len(model) > 1024 {
		return jsonError(http.StatusBadRequest, "invalid_request", "model is too long")
	}
	prompt := body.Prompt
	if strings.TrimSpace(prompt) == "" {
		prompt = "Reply with OK."
	}

	payloadMap := map[string]any{
		"model":    model,
		"stream":   body.Stream,
		"messages": []map[string]string{{"role": "user", "content": prompt}},
	}
	if body.MaxTokens > 0 {
		payloadMap["max_tokens"] = body.MaxTokens
	}
	payloadBytes, errMarshal := json.Marshal(payloadMap)
	if errMarshal != nil {
		return jsonError(http.StatusInternalServerError, "encode_error", errMarshal.Error())
	}

	execReq := HostModelExecutionRequest{
		EntryProtocol:  "openai",
		ExitProtocol:   "openai",
		Model:          model,
		Stream:         body.Stream,
		Body:           payloadBytes,
		Headers:        http.Header{"Content-Type": []string{"application/json"}},
		AuthID:         authID,
		HostCallbackID: req.HostCallbackID,
	}

	if body.Stream {
		return jsonResponse(http.StatusOK, executeStreamTest(caller, execReq))
	}
	return jsonResponse(http.StatusOK, executeNonStreamTest(caller, execReq))
}

func executeNonStreamTest(caller HostCaller, execReq HostModelExecutionRequest) testModelResult {
	started := time.Now()
	raw, err := caller(MethodHostModelExecute, execReq)
	latency := time.Since(started).Milliseconds()
	if err != nil {
		return failureTestResult(execReq.AuthID, execReq.Model, false, latency, nil, err)
	}
	var resp HostModelExecutionResponse
	if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
		return testModelResult{
			OK:         false,
			StatusCode: http.StatusBadGateway,
			LatencyMS:  latency,
			AuthID:     execReq.AuthID,
			Model:      execReq.Model,
			Stream:     false,
			ErrorCode:  "decode_error",
			Error:      errUnmarshal.Error(),
		}
	}
	status := resp.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	reply, reasoning, respModel, usage, bodyErr := parseChatCompletionBody(resp.Body)
	ok := status >= 200 && status < 300 && bodyErr == ""
	errCode := ""
	if !ok && bodyErr != "" {
		errCode = "upstream_error"
	}
	return testModelResult{
		OK:            ok,
		StatusCode:    status,
		LatencyMS:     latency,
		AuthID:        execReq.AuthID,
		Model:         execReq.Model,
		ResponseModel: respModel,
		Stream:        false,
		Reply:         reply,
		Reasoning:     reasoning,
		Usage:         usage,
		ErrorCode:     errCode,
		Error:         bodyErr,
		RawResponse:   truncateText(prettyOrRaw(resp.Body), maxRawResponseBytes),
	}
}

func executeStreamTest(caller HostCaller, execReq HostModelExecutionRequest) testModelResult {
	started := time.Now()
	raw, err := caller(MethodHostModelExecuteStream, execReq)
	if err != nil {
		return failureTestResult(execReq.AuthID, execReq.Model, true, time.Since(started).Milliseconds(), nil, err)
	}
	var streamResp HostModelStreamResponse
	if errUnmarshal := json.Unmarshal(raw, &streamResp); errUnmarshal != nil {
		return testModelResult{
			OK:         false,
			StatusCode: http.StatusBadGateway,
			LatencyMS:  time.Since(started).Milliseconds(),
			AuthID:     execReq.AuthID,
			Model:      execReq.Model,
			Stream:     true,
			ErrorCode:  "decode_error",
			Error:      errUnmarshal.Error(),
		}
	}
	if streamResp.StreamID == "" {
		return testModelResult{
			OK:         false,
			StatusCode: http.StatusBadGateway,
			LatencyMS:  time.Since(started).Milliseconds(),
			AuthID:     execReq.AuthID,
			Model:      execReq.Model,
			Stream:     true,
			ErrorCode:  "empty_stream",
			Error:      "host returned empty stream_id",
		}
	}
	defer func() {
		_, _ = caller(MethodHostModelStreamClose, HostModelStreamCloseRequest{StreamID: streamResp.StreamID})
	}()

	var ttftMS *int64
	var rawBuf bytes.Buffer
	var replyBuf strings.Builder
	var reasoningBuf strings.Builder
	var respModel string
	var usage any
	var sseErr string
	var lineCarry string

	for {
		chunkRaw, errRead := caller(MethodHostModelStreamRead, HostModelStreamReadRequest{StreamID: streamResp.StreamID})
		if errRead != nil {
			return failureTestResult(execReq.AuthID, execReq.Model, true, time.Since(started).Milliseconds(), ttftMS, errRead)
		}
		var chunk HostModelStreamReadResponse
		if errUnmarshal := json.Unmarshal(chunkRaw, &chunk); errUnmarshal != nil {
			return testModelResult{
				OK:          false,
				StatusCode:  http.StatusBadGateway,
				LatencyMS:   time.Since(started).Milliseconds(),
				TTFTMS:      ttftMS,
				AuthID:      execReq.AuthID,
				Model:       execReq.Model,
				Stream:      true,
				ErrorCode:   "decode_error",
				Error:       errUnmarshal.Error(),
				RawResponse: truncateText(rawBuf.String(), maxRawResponseBytes),
			}
		}
		if len(chunk.Payload) > 0 {
			if ttftMS == nil {
				v := time.Since(started).Milliseconds()
				ttftMS = &v
			}
			if rawBuf.Len() < maxRawResponseBytes {
				remain := maxRawResponseBytes - rawBuf.Len()
				if len(chunk.Payload) > remain {
					rawBuf.Write(chunk.Payload[:remain])
				} else {
					rawBuf.Write(chunk.Payload)
				}
			}
			lineCarry = consumeSSEPayload(lineCarry+string(chunk.Payload), &replyBuf, &reasoningBuf, &respModel, &usage, &sseErr)
		}
		if chunk.Error != "" {
			status := streamResp.StatusCode
			if status < 400 {
				status = http.StatusBadGateway
			}
			return testModelResult{
				OK:            false,
				StatusCode:    status,
				LatencyMS:     time.Since(started).Milliseconds(),
				TTFTMS:        ttftMS,
				AuthID:        execReq.AuthID,
				Model:         execReq.Model,
				ResponseModel: respModel,
				Stream:        true,
				Reply:         replyBuf.String(),
				Reasoning:     reasoningBuf.String(),
				Usage:         usage,
				ErrorCode:     "stream_error",
				Error:         chunk.Error,
				RawResponse:   truncateText(rawBuf.String(), maxRawResponseBytes),
			}
		}
		if chunk.Done {
			if strings.TrimSpace(lineCarry) != "" {
				consumeSSELine(lineCarry, &replyBuf, &reasoningBuf, &respModel, &usage, &sseErr)
			}
			break
		}
	}

	status := streamResp.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	errMsg := ""
	errCode := ""
	if replyBuf.Len() == 0 && sseErr != "" {
		errMsg = sseErr
		errCode = "upstream_error"
	}
	return testModelResult{
		OK:            status >= 200 && status < 300 && errMsg == "",
		StatusCode:    status,
		LatencyMS:     time.Since(started).Milliseconds(),
		TTFTMS:        ttftMS,
		AuthID:        execReq.AuthID,
		Model:         execReq.Model,
		ResponseModel: respModel,
		Stream:        true,
		Reply:         replyBuf.String(),
		Reasoning:     reasoningBuf.String(),
		Usage:         usage,
		ErrorCode:     errCode,
		Error:         errMsg,
		RawResponse:   truncateText(rawBuf.String(), maxRawResponseBytes),
	}
}

func failureTestResult(authID, model string, stream bool, latency int64, ttftMS *int64, err error) testModelResult {
	status := http.StatusBadGateway
	code := "execution_failed"
	msg := err.Error()
	var hostErr *HostCallError
	if errors.As(err, &hostErr) && hostErr != nil {
		if hostErr.HTTPStatus > 0 {
			status = hostErr.HTTPStatus
		}
		if hostErr.Code != "" {
			code = hostErr.Code
		}
		if hostErr.Message != "" {
			msg = hostErr.Message
		}
	}
	return testModelResult{
		OK:         false,
		StatusCode: status,
		LatencyMS:  latency,
		TTFTMS:     ttftMS,
		AuthID:     authID,
		Model:      model,
		Stream:     stream,
		ErrorCode:  code,
		Error:      msg,
	}
}

func extractBodyError(rawErr any) string {
	if rawErr == nil {
		return ""
	}
	switch e := rawErr.(type) {
	case string:
		return strings.TrimSpace(e)
	case map[string]any:
		if msg, ok := e["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
		if raw, errMarshal := json.Marshal(e); errMarshal == nil {
			return string(raw)
		}
	default:
		if raw, errMarshal := json.Marshal(e); errMarshal == nil {
			return string(raw)
		}
	}
	return ""
}

func parseChatCompletionBody(raw []byte) (reply, reasoning, respModel string, usage any, bodyErr string) {
	var parsed struct {
		Model   string `json:"model"`
		Usage   any    `json:"usage"`
		Error   any    `json:"error"`
		Choices []struct {
			Message struct {
				Content          any    `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", "", "", nil, ""
	}
	respModel = parsed.Model
	usage = parsed.Usage
	if len(parsed.Choices) > 0 {
		msg := parsed.Choices[0].Message
		reply = extractTextContent(msg.Content)
		reasoning = cmp.Or(msg.ReasoningContent, msg.Reasoning)
		return reply, reasoning, respModel, usage, ""
	}
	return reply, reasoning, respModel, usage, extractBodyError(parsed.Error)
}

func extractTextContent(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case []any:
		var b strings.Builder
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				if text, okText := m["text"].(string); okText {
					b.WriteString(text)
				}
			}
		}
		return b.String()
	default:
		return ""
	}
}

func consumeSSEPayload(chunk string, replyBuf, reasoningBuf *strings.Builder, respModel *string, usage *any, sseErr *string) string {
	lines := strings.Split(chunk, "\n")
	for i := 0; i < len(lines)-1; i++ {
		consumeSSELine(lines[i], replyBuf, reasoningBuf, respModel, usage, sseErr)
	}
	return lines[len(lines)-1]
}

func consumeSSELine(line string, replyBuf, reasoningBuf *strings.Builder, respModel *string, usage *any, sseErr *string) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return
	}
	data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if data == "" || data == "[DONE]" {
		return
	}
	var parsed struct {
		Model   string `json:"model"`
		Usage   any    `json:"usage"`
		Error   any    `json:"error"`
		Choices []struct {
			Delta struct {
				Content          any    `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(data), &parsed); err != nil {
		return
	}
	if parsed.Model != "" && *respModel == "" {
		*respModel = parsed.Model
	}
	if parsed.Usage != nil {
		*usage = parsed.Usage
	}
	if len(parsed.Choices) > 0 {
		delta := parsed.Choices[0].Delta
		if text := extractTextContent(delta.Content); text != "" {
			replyBuf.WriteString(text)
		}
		if r := cmp.Or(delta.ReasoningContent, delta.Reasoning); r != "" {
			reasoningBuf.WriteString(r)
		}
		return
	}
	if *sseErr == "" {
		if msg := extractBodyError(parsed.Error); msg != "" {
			*sseErr = msg
		}
	}
}

func prettyOrRaw(raw []byte) string {
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") == nil {
		return buf.String()
	}
	return string(raw)
}

func truncateText(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit] + "\n... (truncated)"
}

func OKEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Envelope{OK: true, Result: raw})
}

func ErrorEnvelope(code, message string, httpStatus int) []byte {
	raw, _ := json.Marshal(Envelope{
		OK: false,
		Error: &EnvelopeError{
			Code:       strings.TrimSpace(code),
			Message:    strings.TrimSpace(message),
			HTTPStatus: httpStatus,
		},
	})
	return raw
}

func jsonResponse(status int, payload any) ManagementResponse {
	body, err := json.Marshal(payload)
	if err != nil {
		status = http.StatusInternalServerError
		body, _ = json.Marshal(map[string]any{
			"error": map[string]string{
				"code":    "json_error",
				"message": err.Error(),
			},
		})
	}
	return ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       body,
	}
}

func jsonError(status int, code, message string) ManagementResponse {
	return jsonResponse(status, map[string]any{
		"error": map[string]string{
			"code":    strings.TrimSpace(code),
			"message": strings.TrimSpace(message),
		},
	})
}
