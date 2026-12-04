package plugin

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestPluginRegistrationAndUI(t *testing.T) {
	app := NewApp()
	raw, err := app.HandleMethod(MethodPluginRegister, nil)
	if err != nil {
		t.Fatalf("register error: %v", err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if !env.OK {
		t.Fatalf("expected OK envelope")
	}
	var reg Registration
	if err := json.Unmarshal(env.Result, &reg); err != nil {
		t.Fatalf("unmarshal registration: %v", err)
	}
	if reg.SchemaVersion != SchemaVersion || !reg.Capabilities.ManagementAPI {
		t.Fatalf("unexpected registration: %+v", reg)
	}

	reqBytes, _ := json.Marshal(ManagementRequest{
		Method: http.MethodGet,
		Path:   resourceBase + resourceUIPath,
	})
	uiRaw, err := app.HandleMethod(MethodManagementHandle, reqBytes)
	if err != nil {
		t.Fatalf("handle ui error: %v", err)
	}
	var uiEnv Envelope
	if err := json.Unmarshal(uiRaw, &uiEnv); err != nil {
		t.Fatalf("unmarshal ui envelope: %v", err)
	}
	var uiResp ManagementResponse
	if err := json.Unmarshal(uiEnv.Result, &uiResp); err != nil {
		t.Fatalf("unmarshal ui response: %v", err)
	}
	if uiResp.StatusCode != http.StatusOK || !strings.Contains(string(uiResp.Body), "<!doctype html>") {
		t.Fatalf("unexpected ui response status=%d", uiResp.StatusCode)
	}
}

func TestListCredentialsMergesModelsAndFiles(t *testing.T) {
	app := NewApp()
	app.SetHostCaller(func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case MethodHostAuthModels:
			return json.Marshal(HostAuthModelsResponse{
				Credentials: []HostAuthModels{
					{ID: "cred-1", AuthIndex: "idx-1", Provider: "codex", Models: []string{"gpt-5.3-codex", "gpt-5.4", "gpt-5.4"}},
					{ID: "cred-2", AuthIndex: "idx-2", Provider: "openai-compatible-demo", Models: []string{"deepseek-chat"}},
				},
			})
		case MethodHostAuthList:
			return json.Marshal(HostAuthListResponse{
				Files: []HostAuthFileEntry{
					{ID: "cred-1", AuthIndex: "idx-1", Provider: "codex", Email: "user@example.com", Status: "active"},
				},
			})
		default:
			t.Fatalf("unexpected host call %s", method)
			return nil, nil
		}
	})

	reqBytes, _ := json.Marshal(ManagementRequest{
		Method: http.MethodGet,
		Path:   managementBase + routeCredentials,
	})
	raw, err := app.HandleMethod(MethodManagementHandle, reqBytes)
	if err != nil {
		t.Fatalf("list credentials error: %v", err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	var mgmtResp ManagementResponse
	if err := json.Unmarshal(env.Result, &mgmtResp); err != nil {
		t.Fatalf("unmarshal mgmt resp: %v", err)
	}
	if mgmtResp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", mgmtResp.StatusCode)
	}
	var body struct {
		Credentials []credentialItem `json:"credentials"`
	}
	if err := json.Unmarshal(mgmtResp.Body, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if len(body.Credentials) != 2 {
		t.Fatalf("credentials len = %d, want 2", len(body.Credentials))
	}
	wantModels := []string{"gpt-5.4", "gpt-5.3-codex"}
	if body.Credentials[0].DisplayName != "user@example.com" || !slices.Equal(body.Credentials[0].Models, wantModels) {
		t.Fatalf("unexpected first credential: %+v", body.Credentials[0])
	}
	if body.Credentials[1].ID != "cred-2" || body.Credentials[1].Models[0] != "deepseek-chat" {
		t.Fatalf("unexpected second credential: %+v", body.Credentials[1])
	}
}

func TestUniqueSortedModelsDescending(t *testing.T) {
	got := uniqueSortedModels([]string{
		"gemini-2.5-flash",
		"gemini-3-flash",
		"gemini-3.1-flash-lite",
		"gemini-3.8-flash-tiered",
		"gemini-4-hydrogen-high",
		"gemini-2.5-flash-thinking",
		"gpt-5.4",
		"gpt-5.10",
		"gemini-3.1-flash-lite",
	})
	want := []string{
		"gpt-5.10",
		"gpt-5.4",
		"gemini-4-hydrogen-high",
		"gemini-3.8-flash-tiered",
		"gemini-3.1-flash-lite",
		"gemini-3-flash",
		"gemini-2.5-flash-thinking",
		"gemini-2.5-flash",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestExecuteModelTestNonStreamAndStream(t *testing.T) {
	app := NewApp()
	readCount := 0
	var closedStreamID string
	app.SetHostCaller(func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case MethodHostModelExecute:
			req, ok := payload.(HostModelExecutionRequest)
			if !ok {
				t.Fatalf("unexpected payload type %T", payload)
			}
			if req.AuthID != "cred-1" || req.Model != "gpt-5.4" || req.HostCallbackID != "cb-1" {
				t.Fatalf("unexpected exec req: %+v", req)
			}
			return json.Marshal(HostModelExecutionResponse{
				StatusCode: http.StatusOK,
				Body:       []byte(`{"id":"chatcmpl-1","model":"gpt-5.4","choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"total_tokens":5}}`),
			})
		case MethodHostModelExecuteStream:
			return json.Marshal(HostModelStreamResponse{
				StatusCode: http.StatusOK,
				StreamID:   "stream-1",
			})
		case MethodHostModelStreamRead:
			readCount++
			switch readCount {
			case 1:
				return json.Marshal(HostModelStreamReadResponse{
					Payload: []byte("data: {\"model\":\"gpt-5.4\",\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n"),
				})
			case 2:
				return json.Marshal(HostModelStreamReadResponse{
					Payload: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\ndata: [DONE]\n\n"),
					Done:    true,
				})
			default:
				return json.Marshal(HostModelStreamReadResponse{Done: true})
			}
		case MethodHostModelStreamClose:
			req := payload.(HostModelStreamCloseRequest)
			closedStreamID = req.StreamID
			return json.RawMessage(`{}`), nil
		default:
			t.Fatalf("unexpected host call %s", method)
			return nil, nil
		}
	})

	nonStreamBody, _ := json.Marshal(testModelRequest{AuthID: "cred-1", Model: "gpt-5.4", Prompt: "hi", Stream: false})
	reqBytes, _ := json.Marshal(ManagementRequest{
		Method:         http.MethodPost,
		Path:           managementBase + routeTest,
		Body:           nonStreamBody,
		HostCallbackID: "cb-1",
	})
	raw, err := app.HandleMethod(MethodManagementHandle, reqBytes)
	if err != nil {
		t.Fatalf("non-stream error: %v", err)
	}
	var env Envelope
	_ = json.Unmarshal(raw, &env)
	var mgmtResp ManagementResponse
	_ = json.Unmarshal(env.Result, &mgmtResp)
	var res testModelResult
	_ = json.Unmarshal(mgmtResp.Body, &res)
	if !res.OK || res.Reply != "OK" {
		t.Fatalf("unexpected non-stream result: %+v", res)
	}

	streamBody, _ := json.Marshal(testModelRequest{AuthID: "cred-1", Model: "gpt-5.4", Prompt: "hi", Stream: true})
	streamReqBytes, _ := json.Marshal(ManagementRequest{
		Method:         http.MethodPost,
		Path:           managementBase + routeTest,
		Body:           streamBody,
		HostCallbackID: "cb-2",
	})
	streamRaw, err := app.HandleMethod(MethodManagementHandle, streamReqBytes)
	if err != nil {
		t.Fatalf("stream error: %v", err)
	}
	var streamEnv Envelope
	_ = json.Unmarshal(streamRaw, &streamEnv)
	var streamMgmtResp ManagementResponse
	_ = json.Unmarshal(streamEnv.Result, &streamMgmtResp)
	var streamRes testModelResult
	_ = json.Unmarshal(streamMgmtResp.Body, &streamRes)
	if !streamRes.OK || streamRes.Reply != "Hello" || closedStreamID != "stream-1" {
		t.Fatalf("unexpected stream result: %+v closed=%s", streamRes, closedStreamID)
	}
}

func TestExecuteNonStreamDetectsBodyErrorPayload(t *testing.T) {
	app := NewApp()
	app.SetHostCaller(func(method string, payload any) (json.RawMessage, error) {
		return json.Marshal(HostModelExecutionResponse{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"error":{"message":"quota exceeded"}}`),
		})
	})

	reqBody, _ := json.Marshal(testModelRequest{AuthID: "cred-1", Model: "gpt-5.4", Prompt: "hi", Stream: false})
	reqBytes, _ := json.Marshal(ManagementRequest{
		Method: http.MethodPost,
		Path:   managementBase + routeTest,
		Body:   reqBody,
	})
	raw, err := app.HandleMethod(MethodManagementHandle, reqBytes)
	if err != nil {
		t.Fatalf("handle error: %v", err)
	}
	var env Envelope
	_ = json.Unmarshal(raw, &env)
	var mgmtResp ManagementResponse
	_ = json.Unmarshal(env.Result, &mgmtResp)
	var res testModelResult
	_ = json.Unmarshal(mgmtResp.Body, &res)
	if res.OK || res.Error != "quota exceeded" || res.ErrorCode != "upstream_error" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestExecuteStreamDetectsBodyErrorPayload(t *testing.T) {
	app := NewApp()
	app.SetHostCaller(func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case MethodHostModelExecuteStream:
			return json.Marshal(HostModelStreamResponse{
				StatusCode: http.StatusOK,
				StreamID:   "stream-err",
			})
		case MethodHostModelStreamRead:
			return json.Marshal(HostModelStreamReadResponse{
				Payload: []byte("data: {\"error\":{\"message\":\"model overloaded\"}}\n\ndata: [DONE]\n\n"),
				Done:    true,
			})
		case MethodHostModelStreamClose:
			return json.RawMessage(`{}`), nil
		default:
			t.Fatalf("unexpected host call %s", method)
			return nil, nil
		}
	})

	reqBody, _ := json.Marshal(testModelRequest{AuthID: "cred-1", Model: "gpt-5.4", Prompt: "hi", Stream: true})
	reqBytes, _ := json.Marshal(ManagementRequest{
		Method: http.MethodPost,
		Path:   managementBase + routeTest,
		Body:   reqBody,
	})
	raw, err := app.HandleMethod(MethodManagementHandle, reqBytes)
	if err != nil {
		t.Fatalf("handle error: %v", err)
	}
	var env Envelope
	_ = json.Unmarshal(raw, &env)
	var mgmtResp ManagementResponse
	_ = json.Unmarshal(env.Result, &mgmtResp)
	var res testModelResult
	_ = json.Unmarshal(mgmtResp.Body, &res)
	if res.OK || res.Error != "model overloaded" || res.ErrorCode != "upstream_error" {
		t.Fatalf("unexpected stream error result: %+v", res)
	}
}
