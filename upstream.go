package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxUpstreamBody = 1 << 20

type luminousClient struct {
	endpoint string
	http     *http.Client
	logger   *slog.Logger
}

func (l *luminousClient) Exams(ctx context.Context, cookie string) (_ []exam, err error) {
	start := time.Now()
	defer func() { logTool(l.logger, "get_exam_arrangements", start, err) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "xauat-data-ai", Version: "1.0.0"},
		&mcp.ClientOptions{Logger: slog.New(slog.DiscardHandler)})
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: l.endpoint, HTTPClient: l.http, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		return nil, errUpstream
	}
	defer session.Close()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_exam_arrangements",
		Arguments: map[string]string{"school_code": "XAUAT", "cookie": cookie},
	})
	if err != nil || result == nil {
		return nil, errUpstream
	}
	if result.IsError {
		for _, content := range result.Content {
			if msg, ok := content.(*mcp.TextContent); ok {
				switch strings.TrimSpace(msg.Text) {
				case "上游返回 HTTP 401", "上游返回 HTTP 403":
					return nil, errLoginRequired
				}
			}
		}
		return nil, errUpstream
	}

	var items []exam
	if result.StructuredContent != nil {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil || json.Unmarshal(raw, &items) != nil || items == nil {
			return nil, errUpstream
		}
		return items, nil
	}
	for _, content := range result.Content {
		if msg, ok := content.(*mcp.TextContent); ok {
			if json.Unmarshal([]byte(msg.Text), &items) == nil && items != nil {
				return items, nil
			}
		}
	}
	return nil, errUpstream
}

type luckyWikiClient struct {
	endpoint string
	http     *http.Client
	logger   *slog.Logger
}

func (w *luckyWikiClient) Search(ctx context.Context, query string) (_ []string, err error) {
	start := time.Now()
	defer func() { logTool(w.logger, "search_wiki", start, err) }()
	var result struct {
		Articles *[]struct {
			Path string `json:"path"`
		} `json:"articles"`
	}
	if w.call(ctx, "search_wiki", map[string]any{"query": query, "page": 1, "pageSize": 3}, &result) != nil || result.Articles == nil {
		return nil, errUpstream
	}
	paths := make([]string, 0, len(*result.Articles))
	for _, item := range *result.Articles {
		paths = append(paths, item.Path)
	}
	return paths, nil
}

func (w *luckyWikiClient) Article(ctx context.Context, path string) (_ *article, err error) {
	start := time.Now()
	defer func() { logTool(w.logger, "get_article", start, err) }()
	var result struct {
		Article json.RawMessage `json:"article"`
	}
	if w.call(ctx, "get_article", map[string]string{"path": path}, &result) != nil || len(result.Article) == 0 {
		return nil, errUpstream
	}
	var doc *article
	if json.Unmarshal(result.Article, &doc) != nil {
		return nil, errUpstream
	}
	return doc, nil
}

func (w *luckyWikiClient) call(ctx context.Context, name string, arguments any, output any) error {
	var envelope struct {
		Version string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Error   json.RawMessage `json:"error"`
		Result  struct {
			IsError bool            `json:"isError"`
			Raw     json.RawMessage `json:"_raw"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	input := map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": arguments},
	}
	if postJSON(ctx, w.http, w.endpoint, input, &envelope) != nil ||
		envelope.Version != "2.0" || envelope.ID != 1 || len(envelope.Error) != 0 || envelope.Result.IsError {
		return errUpstream
	}
	raw := envelope.Result.Raw
	if len(raw) == 0 {
		for _, item := range envelope.Result.Content {
			if item.Type == "text" && json.Valid([]byte(item.Text)) {
				raw = []byte(item.Text)
				break
			}
		}
	}
	if len(raw) == 0 || json.Unmarshal(raw, output) != nil {
		return errUpstream
	}
	return nil
}

func logTool(logger *slog.Logger, name string, start time.Time, err error) {
	category := "ok"
	switch {
	case errors.Is(err, errLoginRequired):
		category = "login_required"
	case err != nil:
		category = "upstream_error"
	}
	logger.Info("tool_call", "tool", name, "duration_ms", time.Since(start).Milliseconds(), "category", category)
}

func postJSON(ctx context.Context, client *http.Client, endpoint string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return errUpstream
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errUpstream
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errUpstream
	}
	return decodeJSON(resp.Body, output, false)
}

func decodeJSON(body io.Reader, output any, strict bool) error {
	dec := json.NewDecoder(body)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(output); err != nil {
		return err
	}
	err := dec.Decode(new(json.RawMessage))
	switch err {
	case io.EOF:
		return nil
	case nil:
		return errors.New("expected a single JSON value")
	default:
		return err
	}
}

type upstreamTransport struct {
	token string
	base  http.RoundTripper
}

func (t upstreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil {
		resp.Body = http.MaxBytesReader(nil, resp.Body, maxUpstreamBody)
	}
	return resp, err
}

func upstreamHTTP(token string, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: upstreamTransport{token: token, base: http.DefaultTransport},
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
