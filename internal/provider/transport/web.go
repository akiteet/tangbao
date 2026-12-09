package transport

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultWebMaxChars = 16000
	maxWebBodyBytes    = 2 << 20
	webUserAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type WebPageResult struct {
	URL       string `json:"url"`
	Title     string `json:"title,omitempty"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

type WebSearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

var (
	reScriptStyle = regexp.MustCompile(`(?is)<(?:script|style|noscript|svg)[^>]*>.*?</(?:script|style|noscript|svg)>`)
	reHTMLTitle   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reBlockTag    = regexp.MustCompile(`(?i)</?(?:p|div|br|li|tr|h[1-6]|section|article|header|footer|pre|blockquote)[^>]*>`)
	reHTMLTag     = regexp.MustCompile(`(?s)<[^>]+>`)
	reBlankLines  = regexp.MustCompile(`\n{3,}`)

	reDDGLink    = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	reDDGSnippet = regexp.MustCompile(`(?is)<(?:a|div)[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</(?:a|div)>`)

	reBingItem    = regexp.MustCompile(`(?is)<li[^>]*class="[^"]*\bb_algo\b[^"]*"[^>]*>(.*?)</li>`)
	reBingLink    = regexp.MustCompile(`(?is)<h2[^>]*>.*?<a[^>]*href="([^"]+)"[^>]*>(.*?)</a>.*?</h2>`)
	reBingSnippet = regexp.MustCompile(`(?is)<div[^>]*class="[^"]*b_caption[^"]*"[^>]*>.*?<p[^>]*>(.*?)</p>`)
)

func validatePublicWebURL(raw string, allowLoopback bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("only http and https URLs are supported")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return nil, errors.New("URL host is required")
	}
	if !allowLoopback {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "0.0.0.0" {
			return nil, errors.New("local network URLs are not allowed")
		}
		if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()) {
			return nil, errors.New("private or loopback IP URLs are not allowed")
		}
	}
	return u, nil
}

func webHTTPClient(rt http.RoundTripper, allowLoopback bool) (*http.Client, error) {
	if rt == nil {
		return nil, errors.New("web transport required")
	}
	return &http.Client{
		Transport: rt,
		Timeout:   25 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if _, err := validatePublicWebURL(req.URL.String(), allowLoopback); err != nil {
				return err
			}
			return nil
		},
	}, nil
}

func doWebGET(ctx context.Context, client *http.Client, targetURL, accept string) ([]byte, string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", "", errors.New("invalid web request")
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		return nil, "", "", fmt.Errorf("web request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", "", fmt.Errorf("web HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxWebBodyBytes))
	if err != nil {
		return nil, "", "", fmt.Errorf("read web response: %w", err)
	}
	finalURL := targetURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return raw, finalURL, resp.Header.Get("Content-Type"), nil
}

// FetchWebPage retrieves and extracts readable text from an http/https URL.
func FetchWebPage(ctx context.Context, rt http.RoundTripper, rawURL string, maxChars int) (WebPageResult, error) {
	return fetchWebPage(ctx, rt, rawURL, maxChars, false)
}

func fetchWebPage(ctx context.Context, rt http.RoundTripper, rawURL string, maxChars int, allowLoopback bool) (WebPageResult, error) {
	u, err := validatePublicWebURL(rawURL, allowLoopback)
	if err != nil {
		return WebPageResult{}, err
	}
	if maxChars <= 0 {
		maxChars = defaultWebMaxChars
	}
	if maxChars > 60000 {
		maxChars = 60000
	}
	client, err := webHTTPClient(rt, allowLoopback)
	if err != nil {
		return WebPageResult{}, err
	}
	raw, finalURL, contentType, err := doWebGET(ctx, client, u.String(), "text/html,application/xhtml+xml,text/plain,application/json;q=0.9,*/*;q=0.8")
	if err != nil {
		return WebPageResult{}, err
	}
	bodyStr := string(raw)
	title := ""
	content := bodyStr
	ctLower := strings.ToLower(contentType)
	if ctLower == "" || strings.Contains(ctLower, "html") {
		title, content = extractHTMLReadable(bodyStr)
	}
	truncated := false
	if utf8.RuneCountInString(content) > maxChars {
		runes := []rune(content)
		content = strings.TrimSpace(string(runes[:maxChars])) + "\n...[truncated]"
		truncated = true
	}
	return WebPageResult{
		URL:       finalURL,
		Title:     title,
		Content:   content,
		Truncated: truncated,
	}, nil
}

// SearchWeb executes a web search via DuckDuckGo HTML with Bing fallback.
func SearchWeb(ctx context.Context, rt http.RoundTripper, query string, limit int) ([]WebSearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("search query is required")
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 10 {
		limit = 10
	}
	client, err := webHTTPClient(rt, false)
	if err != nil {
		return nil, err
	}

	ddgURL := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query)
	if raw, _, _, ddgErr := doWebGET(ctx, client, ddgURL, "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8"); ddgErr == nil {
		if results := parseDuckDuckGoResults(string(raw), limit); len(results) > 0 {
			return results, nil
		}
	}

	bingURL := "https://www.bing.com/search?q=" + url.QueryEscape(query)
	raw, _, _, bingErr := doWebGET(ctx, client, bingURL, "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
	if bingErr != nil {
		return nil, bingErr
	}
	results := parseBingResults(string(raw), limit)
	if len(results) == 0 {
		return []WebSearchResult{}, nil
	}
	return results, nil
}

func extractHTMLReadable(src string) (title, text string) {
	if m := reHTMLTitle.FindStringSubmatch(src); len(m) == 2 {
		title = cleanInlineText(m[1])
	}
	cleaned := reScriptStyle.ReplaceAllString(src, "\n")
	cleaned = reBlockTag.ReplaceAllString(cleaned, "\n")
	cleaned = reHTMLTag.ReplaceAllString(cleaned, " ")
	cleaned = html.UnescapeString(cleaned)
	lines := strings.Split(strings.ReplaceAll(cleaned, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.Join(strings.Fields(line), " ")
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return title, strings.TrimSpace(reBlankLines.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
}

func cleanInlineText(s string) string {
	s = reHTMLTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

func unwrapDDGURL(raw string) string {
	raw = html.UnescapeString(strings.TrimSpace(raw))
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	if u, err := url.Parse(raw); err == nil {
		if target := u.Query().Get("uddg"); target != "" {
			return target
		}
	}
	return raw
}

func parseDuckDuckGoResults(src string, limit int) []WebSearchResult {
	links := reDDGLink.FindAllStringSubmatch(src, limit*2)
	snippets := reDDGSnippet.FindAllStringSubmatch(src, limit*2)
	var out []WebSearchResult
	for i, m := range links {
		if len(out) >= limit {
			break
		}
		target := unwrapDDGURL(m[1])
		title := cleanInlineText(m[2])
		if target == "" || title == "" {
			continue
		}
		snip := ""
		if i < len(snippets) {
			snip = cleanInlineText(snippets[i][1])
		}
		out = append(out, WebSearchResult{Title: title, URL: target, Snippet: snip})
	}
	return out
}

func parseBingResults(src string, limit int) []WebSearchResult {
	items := reBingItem.FindAllStringSubmatch(src, limit*2)
	var out []WebSearchResult
	for _, item := range items {
		if len(out) >= limit {
			break
		}
		m := reBingLink.FindStringSubmatch(item[1])
		if len(m) < 3 {
			continue
		}
		target := html.UnescapeString(strings.TrimSpace(m[1]))
		title := cleanInlineText(m[2])
		if !strings.HasPrefix(target, "http") || title == "" {
			continue
		}
		snip := ""
		if sm := reBingSnippet.FindStringSubmatch(item[1]); len(sm) >= 2 {
			snip = cleanInlineText(sm[1])
		}
		out = append(out, WebSearchResult{Title: title, URL: target, Snippet: snip})
	}
	return out
}
