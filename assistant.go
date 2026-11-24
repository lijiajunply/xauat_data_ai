package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

var (
	errLoginRequired = errors.New("login_required")
	errUpstream      = errors.New("upstream_error")
	errModel         = errors.New("model_unavailable")
	beijing          = loadBeijing()

	examTimePattern = regexp.MustCompile("^(\\d{4}-\\d{2}-\\d{2})[^0-9]*(\\d{2}:\\d{2})\\s*[-~～—–至]\\s*(\\d{2}:\\d{2})$")
	credentialPair  = regexp.MustCompile("(?i)\\b[a-z0-9_.-]+\\s*=\\s*[^\\s;,]+")
	credentialLabel = regexp.MustCompile("(?i)(?:\\b(?:authorization|cookie|x-edu-session|bearer|student_?id|api[_-]?key|token|password)\\b|学号|密钥|口令|密码)\\s*[:：=]?\\s*[a-z0-9._~%+/=\\p{Nd}-]+")
	studentNumber   = regexp.MustCompile("\\p{Nd}{6,}")
)

type exam struct {
	Name     string `json:"name"`
	Time     string `json:"time"`
	Location string `json:"location"`
}

type article struct {
	Path     string `json:"path"`
	Title    string `json:"title"`
	Markdown string `json:"markdown"`
}

type wikiSource struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	URL     string `json:"url"`
}

type classification struct {
	Intent string `json:"intent"`
	Query  string `json:"query"`
}

type wikiAnswer struct {
	Source  int    `json:"source"`
	Summary string `json:"summary"`
}

type languageModel interface {
	Classify(ctx context.Context, message, wikiTopic string) (classification, error)
	Summarize(ctx context.Context, message, query string, articles []article) (wikiAnswer, error)
}

type examProvider interface {
	Exams(ctx context.Context, session string) ([]exam, error)
}

type wikiProvider interface {
	Search(ctx context.Context, query string) ([]string, error)
	Article(ctx context.Context, path string) (*article, error)
}

type chatInput struct {
	Message string `json:"message"`
	Context struct {
		WikiTopic string `json:"wikiTopic,omitempty"`
	} `json:"context,omitempty"`
}

type component struct {
	Version int    `json:"version"`
	Type    string `json:"type"`
	Data    any    `json:"data"`
}

type reply struct {
	Text      string
	Component *component
	Code      string
	WikiTopic string
}

type assistant struct {
	model    languageModel
	exams    examProvider
	wiki     wikiProvider
	now      func() time.Time
	wikiBase string
	secrets  []string
}

func (a *assistant) respond(ctx context.Context, input chatInput, session string, examAllowed bool) reply {
	secrets := append(append([]string(nil), a.secrets...), session)
	for _, pair := range strings.Split(session, ";") {
		if _, value, ok := strings.Cut(pair, "="); ok && len(strings.TrimSpace(value)) >= 4 {
			secrets = append(secrets, strings.TrimSpace(value))
		}
	}
	message := cleanInput(input.Message, secrets)
	topic := cleanInput(input.Context.WikiTopic, secrets)
	if message == "" {
		return reply{Code: "unsupported", Text: "你可以问我下一场考试，或查询校园办事资料。"}
	}

	task, err := a.model.Classify(ctx, message, topic)
	if err != nil {
		return reply{Code: "model_unavailable", Text: "校园助手暂时无法理解问题，请稍后重试。"}
	}
	switch task.Intent {
	case "next_exam":
		return a.nextExam(ctx, session, examAllowed, secrets)
	case "wiki":
		query := cleanInput(task.Query, secrets)
		if !validText(query, 64) {
			return unavailableWiki()
		}
		return a.answerWiki(ctx, message, query, secrets)
	case "unsupported":
		return reply{Code: "unsupported", Text: "我目前可以查询下一场考试和校园办事资料。"}
	default:
		return reply{Code: "model_unavailable", Text: "校园助手暂时无法理解问题，请稍后重试。"}
	}
}

func (a *assistant) nextExam(ctx context.Context, session string, allowed bool, secrets []string) reply {
	unavailable := reply{Code: "exam_unavailable", Text: "暂时无法查询考试安排，请稍后重试。"}
	login := reply{Code: "login_required", Text: "请在光序重新登录教务后再查询考试。"}
	if !allowed {
		return reply{Code: "exam_disabled", Text: "当前登录类型暂未开放考试查询。"}
	}
	if session == "" {
		return login
	}
	items, err := a.exams.Exams(ctx, session)
	if errors.Is(err, errLoginRequired) {
		return login
	}
	if err != nil {
		return unavailable
	}
	next, err := selectExam(items, a.now())
	if err != nil {
		return unavailable
	}
	if next == nil {
		return reply{Code: "no_upcoming_exam", Text: "教务系统目前没有尚未开始的考试。"}
	}
	for _, field := range []string{next.Name, next.Time, next.Location} {
		if !validText(field, 256) || containsSecret(field, secrets) {
			return unavailable
		}
	}
	return reply{
		Text:      fmt.Sprintf("下一场考试是%s，时间为%s，地点为%s。", next.Name, next.Time, next.Location),
		Component: &component{Version: 1, Type: "exam_card", Data: *next},
		Code:      "ok",
	}
}

func loadBeijing() *time.Location {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(err) // The executable embeds tzdata.
	}
	return location
}

func selectExam(items []exam, now time.Time) (*exam, error) {
	var next *exam
	var earliest time.Time
	for _, item := range items {
		parts := examTimePattern.FindStringSubmatch(strings.TrimSpace(item.Time))
		if parts == nil {
			return nil, errUpstream
		}
		start, err := time.ParseInLocation("2006-01-02 15:04", parts[1]+" "+parts[2], beijing)
		if err != nil {
			return nil, errUpstream
		}
		if _, err := time.Parse("15:04", parts[3]); err != nil {
			return nil, errUpstream
		}
		if start.After(now) && (next == nil || start.Before(earliest)) {
			next, earliest = &item, start
		}
	}
	return next, nil
}

func (a *assistant) answerWiki(ctx context.Context, message, query string, secrets []string) reply {
	paths, err := a.wiki.Search(ctx, query)
	if err != nil {
		return unavailableWiki()
	}

	articles := make([]article, 0, 3)
	seen := make(map[string]bool, 3)
	hadFailure := false
	for _, path := range paths[:min(len(paths), 3)] {
		if !validArticlePath(path) || containsSecret(path, secrets) {
			hadFailure = true
			continue
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		doc, err := a.wiki.Article(ctx, path)
		if err != nil {
			hadFailure = true
			continue
		}
		if doc == nil {
			continue
		}
		if doc.Path != path || !validText(doc.Title, 256) || strings.TrimSpace(doc.Markdown) == "" {
			hadFailure = true
			continue
		}
		if containsSecret(doc.Title, secrets) {
			hadFailure = true
			continue
		}
		publicDoc := *doc
		publicDoc.Markdown = credentialLabel.ReplaceAllString(redactSecrets(doc.Markdown, secrets), " ")
		articles = append(articles, publicDoc)
	}
	if len(articles) == 0 {
		if hadFailure {
			return unavailableWiki()
		}
		return wikiNotFound(query)
	}

	answer, err := a.model.Summarize(ctx, message, query, articles)
	if err != nil {
		return unavailableWiki()
	}
	summary := strings.TrimSpace(answer.Summary)
	if answer.Source == 0 && summary == "" {
		if hadFailure {
			return unavailableWiki()
		}
		return wikiNotFound(query)
	}
	if answer.Source < 1 || answer.Source > len(articles) || !validText(summary, 600) ||
		strings.Contains(summary, "://") || strings.Contains(summary, "](") || containsSecret(summary, secrets) {
		return unavailableWiki()
	}
	source := articles[answer.Source-1]
	link := articleURL(a.wikiBase, source.Path)
	return reply{
		Text:      summary + "\n原文《" + source.Title + "》\n" + link,
		Component: &component{Version: 1, Type: "wiki_source_card", Data: wikiSource{Title: source.Title, Summary: summary, URL: link}},
		Code:      "ok",
		WikiTopic: query,
	}
}

func unavailableWiki() reply {
	return reply{Code: "wiki_unavailable", Text: "暂时无法获取可靠的校园百科答复，请稍后重试。"}
}

func wikiNotFound(query string) reply {
	return reply{Code: "wiki_not_found", Text: "暂未找到能回答这个问题的已发布校园百科文章。", WikiTopic: query}
}

func validText(text string, maxRunes int) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed != "" && len([]rune(trimmed)) <= maxRunes && strings.IndexFunc(trimmed, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n'
	}) < 0
}

func validArticlePath(path string) bool {
	if path == "" || len(path) > 1024 {
		return false
	}
	for index, part := range strings.Split(path, "/") {
		if part == "" || part != strings.TrimSpace(part) || part == "." || part == ".." ||
			strings.ContainsAny(part, "\\?#%") || strings.IndexFunc(part, unicode.IsControl) >= 0 ||
			(index == 0 && (part == "tag" || part == "category")) {
			return false
		}
	}
	return true
}

func articleURL(base, path string) string {
	parts := strings.Split(path, "/")
	for index, part := range parts {
		parts[index] = url.PathEscape(part)
	}
	return base + "/zh/wiki/" + strings.Join(parts, "/")
}

func cleanInput(text string, secrets []string) string {
	text = redactSecrets(text, secrets)
	text = credentialLabel.ReplaceAllString(text, " ")
	text = credentialPair.ReplaceAllString(text, " ")
	text = studentNumber.ReplaceAllString(text, " ")
	return strings.Join(strings.Fields(text), " ")
}

func redactSecrets(text string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, " ")
		}
	}
	return text
}

func containsSecret(text string, secrets []string) bool {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			return true
		}
	}
	return false
}
