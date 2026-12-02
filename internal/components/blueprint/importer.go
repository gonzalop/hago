package blueprint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

var (
	communityTopicRe = regexp.MustCompile(`^https://community\.home-assistant\.io/t/[a-z0-9-]+/(?P<topic>\d+)(?:/(?P<post>\d+)|)$`)
	communityCodeRe  = regexp.MustCompile(`(?s)<code class="lang-([a-z]+)">(.*?)</code>`)
	githubFileRe     = regexp.MustCompile(`^https://github\.com/(.+)/blob/(.+)$`)
	websiteRe        = regexp.MustCompile(`^https://([a-z0-9-]+)\.home-assistant\.io/(.+)\.yaml$`)
)

// ErrUnsupportedURL indicates a fetcher does not handle the given URL.
var ErrUnsupportedURL = errors.New("unsupported URL")

// ImportedBlueprint is ImportedBlueprint in blueprint/importer.py.
type ImportedBlueprint struct {
	SuggestedFilename string
	RawData           string
	Blueprint         *Blueprint
}

func getGitHubImportURL(rawURL string) (string, error) {
	if strings.HasPrefix(rawURL, "https://raw.githubusercontent.com/") {
		return rawURL, nil
	}
	m := githubFileRe.FindStringSubmatch(rawURL)
	if m == nil {
		return "", fmt.Errorf("%w: Not a GitHub file url", ErrUnsupportedURL)
	}
	return "https://raw.githubusercontent.com/" + m[1] + "/" + m[2], nil
}

func getCommunityPostImportURL(rawURL string) (string, error) {
	m := communityTopicRe.FindStringSubmatch(rawURL)
	if m == nil {
		return "", fmt.Errorf("%w: Not a topic url", ErrUnsupportedURL)
	}
	jsonURL := rawURL
	if post := m[2]; post != "" {
		jsonURL = jsonURL[:len(jsonURL)-len(post)-1]
	}
	return jsonURL + ".json", nil
}

type communityTopic struct {
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	PostStream struct {
		Posts []struct {
			Username  string `json:"username"`
			UpdatedAt string `json:"updated_at"`
			Cooked    string `json:"cooked"`
		} `json:"posts"`
	} `json:"post_stream"`
}

func extractBlueprintFromCommunityTopic(topic communityTopic) (*ImportedBlueprint, error) {
	if len(topic.PostStream.Posts) == 0 {
		return nil, &core.HomeAssistantError{Msg: "Invalid community topic payload"}
	}
	post := topic.PostStream.Posts[0]
	matches := communityCodeRe.FindAllStringSubmatch(post.Cooked, -1)
	var bp *Blueprint
	var blockContent string
	for _, m := range matches {
		syntax, content := m[1], m[2]
		if syntax != "auto" && syntax != "yaml" {
			continue
		}
		blockContent = html.UnescapeString(strings.TrimSpace(content))
		data, err := parseYAMLDict(blockContent)
		if err != nil {
			if syntax == "yaml" {
				return nil, err
			}
			continue
		}
		if !IsBlueprintConfig(data) {
			continue
		}
		bp, err = NewBlueprint(data, SpecOptions{Schema: BlueprintSchema})
		if err != nil {
			return nil, err
		}
		break
	}
	if bp == nil {
		return nil, &core.HomeAssistantError{
			Msg: "No valid blueprint found in the topic. Blueprint syntax blocks need to be marked as YAML or no syntax.",
		}
	}
	return &ImportedBlueprint{
		SuggestedFilename: post.Username + "/" + topic.Slug,
		RawData:           blockContent,
		Blueprint:         bp,
	}, nil
}

func doGet(ctx context.Context, client *http.Client, targetURL string, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("HTTP %d fetching %s", resp.StatusCode, targetURL)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	return body, nil
}

func fetchFromCommunityPost(ctx context.Context, client *http.Client, rawURL string) (*ImportedBlueprint, error) {
	importURL, err := getCommunityPostImportURL(rawURL)
	if err != nil {
		return nil, err
	}
	body, err := doGet(ctx, client, importURL, "application/json")
	if err != nil {
		return nil, err
	}
	var topic communityTopic
	if err := json.Unmarshal(body, &topic); err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	if topic.Slug == "" || topic.Title == "" || len(topic.PostStream.Posts) == 0 {
		return nil, &core.HomeAssistantError{Msg: "Invalid community post JSON"}
	}
	return extractBlueprintFromCommunityTopic(topic)
}

func urlPathParts(u *url.URL) []string {
	trimmed := strings.TrimPrefix(u.Path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func fetchFromGitHubURL(ctx context.Context, client *http.Client, rawURL string) (*ImportedBlueprint, error) {
	importURL, err := getGitHubImportURL(rawURL)
	if err != nil {
		return nil, err
	}
	body, err := doGet(ctx, client, importURL, "")
	if err != nil {
		return nil, err
	}
	rawYAML := string(body)
	data, err := parseYAMLDict(rawYAML)
	if err != nil {
		return nil, err
	}
	bp, err := NewBlueprint(data, SpecOptions{Schema: BlueprintSchema})
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(importURL)
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	parts := urlPathParts(u)
	var owner, file string
	if len(parts) > 0 {
		owner = parts[0]
		file = parts[len(parts)-1]
	}
	suggested := strings.TrimSuffix(owner+"/"+file, ".yaml")
	return &ImportedBlueprint{SuggestedFilename: suggested, RawData: rawYAML, Blueprint: bp}, nil
}

func fetchFromGitHubGistURL(ctx context.Context, client *http.Client, rawURL string) (*ImportedBlueprint, error) {
	if !strings.HasPrefix(rawURL, "https://gist.github.com/") {
		return nil, fmt.Errorf("%w: Not a GitHub gist url", ErrUnsupportedURL)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	parts := urlPathParts(u)
	if len(parts) < 2 {
		return nil, &core.HomeAssistantError{Msg: "Invalid GitHub gist url"}
	}
	gistID := parts[1]
	body, err := doGet(ctx, client, "https://api.github.com/gists/"+gistID, "application/vnd.github.v3+json")
	if err != nil {
		return nil, err
	}
	var gist struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
		Files map[string]struct {
			Content string `json:"content"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &gist); err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	names := make([]string, 0, len(gist.Files))
	for name := range gist.Files {
		names = append(names, name)
	}
	sort.Strings(names)

	var bp *Blueprint
	var foundName, content string
	for _, filename := range names {
		if !strings.HasSuffix(filename, ".yaml") {
			continue
		}
		content = gist.Files[filename].Content
		data, err := parseYAMLDict(content)
		if err != nil {
			return nil, err
		}
		if !IsBlueprintConfig(data) {
			continue
		}
		bp, err = NewBlueprint(data, SpecOptions{Schema: BlueprintSchema})
		if err != nil {
			return nil, err
		}
		foundName = filename
		break
	}
	if bp == nil {
		return nil, &core.HomeAssistantError{
			Msg: "No valid blueprint found in the gist. The blueprint file needs to end with '.yaml'",
		}
	}
	return &ImportedBlueprint{
		SuggestedFilename: gist.Owner.Login + "/" + strings.TrimSuffix(foundName, ".yaml"),
		RawData:           content,
		Blueprint:         bp,
	}, nil
}

func fetchFromWebsiteURL(ctx context.Context, client *http.Client, rawURL string) (*ImportedBlueprint, error) {
	if !websiteRe.MatchString(rawURL) {
		return nil, fmt.Errorf("%w: Not a Home Assistant website URL", ErrUnsupportedURL)
	}
	body, err := doGet(ctx, client, rawURL, "")
	if err != nil {
		return nil, err
	}
	rawYAML := string(body)
	data, err := parseYAMLDict(rawYAML)
	if err != nil {
		return nil, err
	}
	bp, err := NewBlueprint(data, SpecOptions{Schema: BlueprintSchema})
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(rawURL)
	last := path.Base(u.Path)
	return &ImportedBlueprint{
		SuggestedFilename: "homeassistant/" + strings.TrimSuffix(last, ".yaml"),
		RawData:           rawYAML,
		Blueprint:         bp,
	}, nil
}

func fetchFromGenericURL(ctx context.Context, client *http.Client, rawURL string) (*ImportedBlueprint, error) {
	body, err := doGet(ctx, client, rawURL, "")
	if err != nil {
		return nil, err
	}
	rawYAML := string(body)
	data, err := parseYAMLDict(rawYAML)
	if err != nil {
		return nil, err
	}
	bp, err := NewBlueprint(data, SpecOptions{Schema: BlueprintSchema})
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: err.Error()}
	}
	last := path.Base(u.Path)
	return &ImportedBlueprint{
		SuggestedFilename: u.Hostname() + "/" + strings.TrimSuffix(last, ".yaml"),
		RawData:           rawYAML,
		Blueprint:         bp,
	}, nil
}

type fetcherFunc func(ctx context.Context, client *http.Client, rawURL string) (*ImportedBlueprint, error)

var fetchFunctions = []fetcherFunc{
	fetchFromCommunityPost,
	fetchFromGitHubURL,
	fetchFromGitHubGistURL,
	fetchFromWebsiteURL,
	fetchFromGenericURL,
}

func isPublicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLoopback() &&
		!addr.IsLinkLocalUnicast() && !addr.IsLinkLocalMulticast() && !addr.IsMulticast() && !addr.IsUnspecified()
}

var defaultImportClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			dialer := &net.Dialer{Timeout: 10 * time.Second}
			var lastErr error
			for _, ipAddr := range ips {
				if !isPublicIP(ipAddr.IP) {
					return nil, fmt.Errorf("blueprint import blocked non-public address %s", ipAddr.IP)
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("blueprint import: no addresses for %s", host)
		},
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("unsupported redirect scheme %q", req.URL.Scheme)
		}
		return nil
	},
}

// FetchFromURL fetches and validates a blueprint from rawURL, setting source_url
// in its metadata.
func FetchFromURL(ctx context.Context, client *http.Client, rawURL string) (*ImportedBlueprint, error) {
	if client == nil {
		client = defaultImportClient
	}
	for _, fn := range fetchFunctions {
		imported, err := fn(ctx, client, rawURL)
		if errors.Is(err, ErrUnsupportedURL) {
			continue
		}
		if err != nil {
			return nil, err
		}
		u := rawURL
		imported.Blueprint.UpdateMetadata(&u)
		return imported, nil
	}
	return nil, &core.HomeAssistantError{Msg: "Unsupported URL"}
}

func listToPy(items []string) *pyval.List {
	if len(items) == 0 {
		return nil
	}
	l := pyval.NewList()
	for _, s := range items {
		l.Items = append(l.Items, s)
	}
	return l
}
