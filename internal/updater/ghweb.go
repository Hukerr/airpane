//go:build windows

package updater

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// WebReleaseEntry is a release entry parsed from GitHub's public releases.atom feed.
// Unlike api.github.com, github.com web feeds are not capped by the 60 req/hr unauthenticated
// REST API quota that shared proxy exit IPs frequently hit.
type WebReleaseEntry struct {
	TagName string
	Title   string
	HTMLURL string
	Updated string
	Notes   string
}

// WebAsset is a release asset parsed from GitHub's public /releases/expanded_assets/<tag> fragment.
type WebAsset struct {
	Name        string
	Size        int64
	Digest      string // e.g. "sha256:abcd..."
	DownloadURL string
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID      string     `xml:"id"`
	Title   string     `xml:"title"`
	Updated string     `xml:"updated"`
	Links   []atomLink `xml:"link"`
	Content string     `xml:"content"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

var (
	reHTMLListItem   = regexp.MustCompile(`(?is)<li\b[^>]*>.*?</li>`)
	reDownloadHref   = regexp.MustCompile(`(?is)<a\b[^>]*\bhref="([^"]*/releases/download/[^"]+)"`)
	reSHA256Digest   = regexp.MustCompile(`(?i)\bsha256:([0-9a-f]{64})\b`)
	reClipboardAsset = regexp.MustCompile(`(?is)<clipboard-copy\b[^>]*>`)
	reAriaLabel      = regexp.MustCompile(`(?is)\baria-label="([^"]+)"`)
	reAttrValue      = regexp.MustCompile(`(?is)\bvalue="(sha256:[0-9a-f]{64})"`)
	reHumanSize      = regexp.MustCompile(`(?i)>\s*([0-9]+(?:\.[0-9]+)?)\s*(bytes|b|kib|kb|mib|mb|gib|gb)\s*<`)
	reHTMLBlockEnd   = regexp.MustCompile(`(?i)</(?:p|div|h[1-6]|li|tr|ul|ol|blockquote|pre)>|<br\s*/?>`)
	reHTMLLIStart    = regexp.MustCompile(`(?i)<li\b[^>]*>`)
	reHTMLTag        = regexp.MustCompile(`(?s)<[^>]+>`)
	reMultiBlankLine = regexp.MustCompile(`\n{3,}`)
)

const (
	maxAtomBytes           = 2 << 20 // 2 MiB
	maxExpandedAssetsBytes = 2 << 20 // 2 MiB
)

// FetchWebReleasesAtom downloads and parses a GitHub repository's releases.atom XML feed.
func FetchWebReleasesAtom(ctx context.Context, cli *http.Client, atomURL, userAgent string) ([]WebReleaseEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, atomURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/atom+xml, application/xml;q=0.9, */*;q=0.8")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var feed atomFeed
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxAtomBytes)).Decode(&feed); err != nil {
		return nil, fmt.Errorf("解析 Atom 列表失败: %w", err)
	}

	entries := make([]WebReleaseEntry, 0, len(feed.Entries))
	for _, e := range feed.Entries {
		var htmlURL string
		for _, l := range e.Links {
			if l.Href == "" {
				continue
			}
			if l.Rel == "" || strings.EqualFold(l.Rel, "alternate") {
				htmlURL = strings.TrimSpace(l.Href)
				break
			}
		}
		tag := extractTagFromReleaseURL(htmlURL)
		if tag == "" {
			tag = extractTagFromAtomID(e.ID)
		}
		if tag == "" {
			continue
		}
		entries = append(entries, WebReleaseEntry{
			TagName: tag,
			Title:   strings.TrimSpace(e.Title),
			HTMLURL: htmlURL,
			Updated: strings.TrimSpace(e.Updated),
			Notes:   HTMLToPlainText(e.Content),
		})
	}
	return entries, nil
}

// ResolveLatestReleaseTag resolves the stable latest release tag via GitHub's /releases/latest
// HTTP redirect without calling api.github.com.
func ResolveLatestReleaseTag(ctx context.Context, cli *http.Client, latestWebURL, userAgent string) (string, error) {
	noRedirect := *cli
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestWebURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/html, */*;q=0.8")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if tag := extractTagFromReleaseURL(loc); tag != "" {
			return tag, nil
		}
		return "", fmt.Errorf("未从重定向地址解析到版本号")
	}
	if resp.StatusCode == http.StatusOK && resp.Request != nil && resp.Request.URL != nil {
		if tag := extractTagFromReleaseURL(resp.Request.URL.String()); tag != "" {
			return tag, nil
		}
	}
	return "", fmt.Errorf("HTTP %d", resp.StatusCode)
}

// FetchWebExpandedAssets downloads and parses GitHub's /releases/expanded_assets/<tag> fragment.
func FetchWebExpandedAssets(ctx context.Context, cli *http.Client, expandedBase, webBase, tag, userAgent string) ([]WebAsset, error) {
	base := strings.TrimRight(strings.TrimSpace(expandedBase), "/")
	if base == "" || strings.TrimSpace(tag) == "" {
		return nil, fmt.Errorf("缺少资源地址或标签")
	}
	u := base + "/" + url.PathEscape(strings.TrimSpace(tag))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/html, */*;q=0.8")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxExpandedAssetsBytes))
	if err != nil {
		return nil, err
	}
	return ParseExpandedAssetsHTML(string(raw), webBase), nil
}

// ParseExpandedAssetsHTML extracts release asset names, download URLs, SHA-256 digests, and
// approximate display sizes from GitHub's expanded_assets HTML fragment.
func ParseExpandedAssetsHTML(htmlBody, webBase string) []WebAsset {
	baseURL, err := url.Parse(strings.TrimSpace(webBase))
	if err != nil || baseURL.Scheme == "" || baseURL.Host == "" {
		baseURL, _ = url.Parse("https://github.com")
	}

	var assets []WebAsset
	seen := make(map[string]struct{})
	addAsset := func(rawHref, digest string, size int64) {
		dlURL, name := resolveSafeDownloadURL(baseURL, html.UnescapeString(strings.TrimSpace(rawHref)))
		if dlURL == "" || name == "" {
			return
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		assets = append(assets, WebAsset{
			Name:        name,
			Size:        size,
			Digest:      digest,
			DownloadURL: dlURL,
		})
	}

	// Primary path: each asset lives inside its own <li> row so href, digest, and size stay scoped.
	for _, item := range reHTMLListItem.FindAllString(htmlBody, -1) {
		hm := reDownloadHref.FindStringSubmatch(item)
		if len(hm) < 2 {
			continue
		}
		var digest string
		if dm := reSHA256Digest.FindStringSubmatch(item); len(dm) >= 2 {
			digest = "sha256:" + strings.ToLower(dm[1])
		}
		var size int64
		if sm := reHumanSize.FindStringSubmatch(item); len(sm) >= 3 {
			size = ParseHumanSize(sm[1] + " " + sm[2])
		}
		addAsset(hm[1], digest, size)
	}
	if len(assets) > 0 {
		return assets
	}

	// Fallback path in case GitHub replaces <li> rows with another container element:
	// pair any download anchor with <clipboard-copy aria-label="... <filename>" value="sha256:...">.
	clipDigests := make(map[string]string)
	for _, tag := range reClipboardAsset.FindAllString(htmlBody, -1) {
		vm := reAttrValue.FindStringSubmatch(tag)
		am := reAriaLabel.FindStringSubmatch(tag)
		if len(vm) >= 2 && len(am) >= 2 {
			label := strings.ToLower(html.UnescapeString(am[1]))
			clipDigests[label] = strings.ToLower(vm[1])
		}
	}
	for _, hm := range reDownloadHref.FindAllStringSubmatch(htmlBody, -1) {
		if len(hm) < 2 {
			continue
		}
		_, name := resolveSafeDownloadURL(baseURL, html.UnescapeString(strings.TrimSpace(hm[1])))
		if name == "" {
			continue
		}
		lowName := strings.ToLower(name)
		var digest string
		for label, d := range clipDigests {
			if strings.HasSuffix(label, " "+lowName) || strings.Contains(label, lowName) {
				digest = d
				break
			}
		}
		addAsset(hm[1], digest, 0)
	}
	return assets
}

func resolveSafeDownloadURL(baseURL *url.URL, rawHref string) (string, string) {
	if rawHref == "" {
		return "", ""
	}
	ref, err := url.Parse(rawHref)
	if err != nil {
		return "", ""
	}
	resolved := baseURL.ResolveReference(ref)
	if !strings.Contains(resolved.Path, "/releases/download/") {
		return "", ""
	}
	if !isAllowedAssetURL(baseURL, resolved) {
		return "", ""
	}
	baseName := path.Base(resolved.Path)
	if baseName == "" || baseName == "." || baseName == "/" {
		return "", ""
	}
	if unesc, err := url.PathUnescape(baseName); err == nil && unesc != "" {
		baseName = unesc
	}
	return resolved.String(), baseName
}

func isAllowedAssetURL(baseURL, target *url.URL) bool {
	if target == nil || target.Host == "" {
		return false
	}
	scheme := strings.ToLower(target.Scheme)
	baseScheme := strings.ToLower(baseURL.Scheme)
	host := strings.ToLower(target.Hostname())
	baseHost := strings.ToLower(baseURL.Hostname())

	if scheme != "https" {
		// Permit plain HTTP only when tests point webBase at a loopback mock server.
		if !(scheme == "http" && baseScheme == "http" && host == baseHost && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
			return false
		}
	}
	return host == baseHost ||
		host == "github.com" ||
		host == "objects.githubusercontent.com" ||
		host == "release-assets.githubusercontent.com"
}

func extractTagFromReleaseURL(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return ""
	}
	const marker = "/releases/tag/"
	idx := strings.Index(s, marker)
	if idx < 0 {
		return ""
	}
	rest := s[idx+len(marker):]
	if q := strings.IndexAny(rest, "?#/"); q >= 0 {
		rest = rest[:q]
	}
	if unesc, err := url.PathUnescape(rest); err == nil {
		rest = unesc
	}
	return strings.TrimSpace(rest)
}

func extractTagFromAtomID(rawID string) string {
	s := strings.TrimSpace(rawID)
	idx := strings.LastIndexByte(s, '/')
	if idx < 0 || idx+1 >= len(s) {
		return ""
	}
	tag := strings.TrimSpace(s[idx+1:])
	if strings.EqualFold(tag, "releases") {
		return ""
	}
	return tag
}

// ParseHumanSize converts GitHub's display sizes (e.g. "19.6 MB", "842 KB") into approximate bytes.
// GitHub formats release sizes using binary powers of 1024.
func ParseHumanSize(raw string) int64 {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) != 2 {
		return 0
	}
	val, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || val <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0
	}
	var unit float64
	switch strings.ToLower(fields[1]) {
	case "b", "bytes":
		unit = 1
	case "kb", "kib":
		unit = 1024
	case "mb", "mib":
		unit = 1024 * 1024
	case "gb", "gib":
		unit = 1024 * 1024 * 1024
	default:
		return 0
	}
	return int64(math.Round(val * unit))
}

// HTMLToPlainText converts Atom release note HTML into clean readable plain text.
func HTMLToPlainText(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = reHTMLLIStart.ReplaceAllString(s, "• ")
	s = reHTMLBlockEnd.ReplaceAllString(s, "\n")
	s = reHTMLTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)

	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	s = strings.Join(lines, "\n")
	s = reMultiBlankLine.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// ExtractGitHubAPIMessage extracts the human-readable "message" field from a GitHub REST API JSON
// error response so toasts never dump raw JSON blobs with documentation URLs.
func ExtractGitHubAPIMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &payload) == nil && strings.TrimSpace(payload.Message) != "" {
		msg := strings.TrimSpace(payload.Message)
		if idx := strings.Index(msg, " (But here's the good news:"); idx > 0 {
			msg = strings.TrimSpace(msg[:idx])
		}
		return msg
	}
	runes := []rune(trimmed)
	if len(runes) > 160 {
		return strings.TrimSpace(string(runes[:160])) + "..."
	}
	return trimmed
}

// IsGitHubRateLimit reports whether an HTTP response indicates GitHub REST API rate limiting.
func IsGitHubRateLimit(status int, header http.Header, body []byte) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if status != http.StatusForbidden {
		return false
	}
	if header != nil && strings.TrimSpace(header.Get("X-RateLimit-Remaining")) == "0" {
		return true
	}
	low := strings.ToLower(string(body))
	return strings.Contains(low, "rate limit") || strings.Contains(low, "secondary rate")
}

// ParseRateLimitReset computes a bounded cooldown deadline from X-RateLimit-Reset (1m..15m).
func ParseRateLimitReset(header http.Header, now time.Time) time.Time {
	const (
		minCooldown = 1 * time.Minute
		defCooldown = 10 * time.Minute
		maxCooldown = 15 * time.Minute
	)
	if header != nil {
		if raw := strings.TrimSpace(header.Get("X-RateLimit-Reset")); raw != "" {
			if sec, err := strconv.ParseInt(raw, 10, 64); err == nil && sec > 0 {
				until := time.Unix(sec, 0)
				d := until.Sub(now)
				if d < minCooldown {
					return now.Add(minCooldown)
				}
				if d > maxCooldown {
					return now.Add(maxCooldown)
				}
				return until
			}
		}
	}
	return now.Add(defCooldown)
}

// ghAPIError records a structured failure from api.github.com for concise user-facing fallback errors.
type ghAPIError struct {
	StatusCode int
	RateLimit  bool
	Message    string
	Err        error
}

func (e *ghAPIError) Error() string {
	if e.RateLimit {
		return fmt.Sprintf("GitHub API 限流（HTTP %d）", e.StatusCode)
	}
	if e.StatusCode > 0 {
		if e.Message != "" {
			return fmt.Sprintf("GitHub API 返回 HTTP %d（%s）", e.StatusCode, e.Message)
		}
		return fmt.Sprintf("GitHub API 返回 HTTP %d", e.StatusCode)
	}
	if e.Err != nil {
		return fmt.Sprintf("连接 GitHub 失败: %v", e.Err)
	}
	return e.Message
}

func (e *ghAPIError) Unwrap() error {
	return e.Err
}

// NewGitHubAPIError builds a concise structured error for a non-200 api.github.com response.
func NewGitHubAPIError(status int, header http.Header, body []byte) error {
	return &ghAPIError{
		StatusCode: status,
		RateLimit:  IsGitHubRateLimit(status, header, body),
		Message:    ExtractGitHubAPIMessage(body),
	}
}

// FormatFallbackCheckError returns a concise Chinese error message when both GitHub API and the
// web feed fallback fail.
func FormatFallbackCheckError(apiErr, webErr error, manualHint string) error {
	var ge *ghAPIError
	if errors.As(apiErr, &ge) && ge.RateLimit {
		return fmt.Errorf("当前出口 IP 触发 GitHub 限流（HTTP %d），网页备用源也不可达（%v）；请切换代理节点后重试，或%s", ge.StatusCode, webErr, manualHint)
	}
	if apiErr != nil && webErr != nil {
		return fmt.Errorf("%v；网页备用源也失败（%v），请检查网络或%s", apiErr, webErr, manualHint)
	}
	if webErr != nil {
		return fmt.Errorf("检查更新失败（%v），请检查网络或%s", webErr, manualHint)
	}
	return apiErr
}
