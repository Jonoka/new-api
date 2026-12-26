package cangyuanaudio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

var (
	ErrRejected  = errors.New("audio submission rejected")
	ErrUncertain = errors.New("audio task requires polling or reconciliation")
	ErrArtifact  = errors.New("audio result unavailable or invalid")
	taskID       = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,192}$`)
)

type Client struct {
	origin      string
	key         string
	resultHosts map[string]bool
	http        *http.Client
	api         *http.Client
}

// NewClient takes the dedicated channel origin and an operator-supplied list
// of exact artifact hostnames. Use a separate request without auth for each URL.
func NewClient(origin, key string, resultHosts []string) (*Client, error) {
	u, err := url.Parse(origin)
	if err != nil || !secureHost(u) || (u.Path != "" && u.Path != "/") || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") {
		return nil, ErrRequest
	}
	hosts := make(map[string]bool)
	for _, host := range resultHosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if host != "" {
			hosts[host] = true
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: publicAddress}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext:            dialer.DialContext,
			TLSHandshakeTimeout:    10 * time.Second,
			IdleConnTimeout:        30 * time.Second,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 64 << 10,
		},
		Timeout:       60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// Only the explicitly configured channel origin can use an administrator's
	// private network. Provider-supplied results always use the public dialer.
	apiTransport := client.Transport.(*http.Transport).Clone()
	apiTransport.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	api := &http.Client{Transport: apiTransport, Timeout: client.Timeout, CheckRedirect: client.CheckRedirect}
	return &Client{origin: "https://" + u.Host, key: key, resultHosts: hosts, http: client, api: api}, nil
}

func secureOrigin(u *url.URL) bool {
	return secureHost(u) && (u.Host == u.Hostname() || u.Port() == "443")
}

func secureHost(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Fragment == "" &&
		u.Hostname() != "" && net.ParseIP(u.Hostname()) == nil &&
		!strings.ContainsAny(u.Hostname(), "%:")
}

func (c *Client) Close() {
	c.api.CloseIdleConnections()
	c.http.CloseIdleConnections()
}

// Check the actual socket destination after DNS resolution, before connect.
func publicAddress(_, address string, _ syscall.RawConn) error {
	host, port, err := net.SplitHostPort(address)
	policy := common.SSRFProtection{}
	if err != nil || port != "443" || !policy.IsIPAccessAllowed(net.ParseIP(host)) {
		return ErrArtifact
	}
	return nil
}

func (c *Client) Submit(ctx context.Context, order *Order) (Snapshot, error) {
	if order == nil || len(order.body) == 0 {
		return Snapshot{}, ErrRequest
	}
	return c.exchange(ctx, http.MethodPost, order.path, order.contentType, bytes.NewReader(order.body), order.Delivery, "")
}

func (c *Client) Poll(ctx context.Context, delivery Delivery, id string) (Snapshot, error) {
	if !ValidProviderID(id) {
		return Snapshot{}, ErrRequest
	}
	return c.exchange(ctx, http.MethodGet, "/v1/audio/tasks/"+id, "", nil, delivery, id)
}

func ValidProviderID(id string) bool {
	return len(id) <= 191 && taskID.MatchString(id)
}

func (c *Client) exchange(ctx context.Context, method, path, contentType string, body io.Reader, delivery Delivery, id string) (Snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, body)
	if err != nil {
		return Snapshot{}, ErrRequest
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.GetBody = nil
	resp, err := c.api.Do(req)
	if err != nil {
		return Snapshot{ProviderID: id}, ErrUncertain
	}
	defer resp.Body.Close()
	return decode(resp, delivery, id)
}

type receiptID string

// Repeated JSON keys must not silently overwrite an earlier identity.
func (id *receiptID) UnmarshalJSON(raw []byte) error {
	var value string
	if common.Unmarshal(raw, &value) != nil || !ValidProviderID(value) || (*id != "" && string(*id) != value) {
		return ErrUncertain
	}
	*id = receiptID(value)
	return nil
}

type receipt struct {
	ID       receiptID       `json:"id"`
	TaskID   receiptID       `json:"task_id"`
	Object   string          `json:"object"`
	Type     string          `json:"type"`
	Status   json.RawMessage `json:"status"`
	Model    string          `json:"model"`
	Data     json.RawMessage `json:"data"`
	Metadata json.RawMessage `json:"metadata"`
	Error    json.RawMessage `json:"error"`
}

type item struct {
	Kind     string  `json:"kind"`
	URL      string  `json:"url,omitempty"`
	Text     string  `json:"text,omitempty"`
	Metadata *timing `json:"metadata,omitempty"`
}

// Snapshot is internal. Persist the provider ID before resolving an artifact,
// including when a malformed result accompanies an otherwise valid receipt.
type Snapshot struct {
	ProviderID string        `json:"-"`
	RetryAfter time.Duration `json:"-"`
	Status     string        `json:"-"`
	delivery   Delivery
	metadata   metadata
	data       []item
}

func decode(resp *http.Response, delivery Delivery, expected string) (Snapshot, error) {
	snapshot := Snapshot{ProviderID: expected, delivery: delivery}
	retry := resp.Header.Get("Retry-After")
	if seconds, err := strconv.Atoi(retry); err == nil && seconds > 0 {
		snapshot.RetryAfter = time.Duration(min(seconds, 3600)) * time.Second
	} else if until, err := http.ParseTime(retry); err == nil && until.After(time.Now()) {
		snapshot.RetryAfter = min(time.Until(until)+time.Second, time.Hour)
	}
	uncertain := snapshot
	headers := resp.Header.Values("X-Cangyuan-Task-Id")
	headerID := resp.Header.Get("X-Cangyuan-Task-Id")
	if len(headers) > 0 && (!ValidProviderID(headerID) || len(headers) != 1 ||
		(expected != "" && headerID != expected)) {
		return snapshot, ErrUncertain
	}
	timeout := resp.StatusCode == http.StatusGatewayTimeout
	raw, ok := readBounded(resp.Body, maxReceipt)
	if !ok {
		return uncertain, ErrUncertain
	}
	// Decode only identity strings. Provider status, data and error fields may
	// change shape on 504 and must never hide an inconsistent task number.
	trimmed := bytes.TrimSpace(raw)
	if timeout && headerID != "" && !bytes.HasPrefix(trimmed, []byte("{")) {
		if !utf8.Valid(trimmed) || !strings.HasPrefix(http.DetectContentType(trimmed), "text/plain") || bytes.HasPrefix(trimmed, []byte("[")) || bytes.HasPrefix(trimmed, []byte("\"")) || bytes.ContainsAny(trimmed, "{}") {
			return uncertain, ErrUncertain
		}
		snapshot.ProviderID, snapshot.Status = headerID, "in_progress"
		return snapshot, nil
	}
	var result receipt
	if common.Unmarshal(raw, &result) != nil {
		return uncertain, ErrUncertain
	}
	if result.TaskID != "" {
		if result.ID != "" && result.ID != result.TaskID {
			return uncertain, ErrUncertain
		}
		result.ID = result.TaskID
	}
	id := string(result.ID)
	if timeout && headerID != "" {
		if (id != "" && id != headerID) || (result.Object != "" && result.Object != "audio.task") ||
			(result.Type != "" && result.Type != delivery.Type) || (result.Model != "" && result.Model != expectedModel(delivery.Type)) {
			return uncertain, ErrUncertain
		}
		snapshot.ProviderID, snapshot.Status = headerID, "in_progress"
		return snapshot, nil
	}
	// An error querying an existing task cannot reject the original order.
	var status string
	statusValid := len(result.Status) == 0 || common.Unmarshal(result.Status, &status) == nil
	if expected == "" && headerID == "" && id == "" && result.Object == "" && statusValid && status == "" {
		switch resp.StatusCode {
		case 400, 401, 403, 413, 415, 422, 429:
			var rejection struct {
				Message string `json:"message"`
			}
			if common.Unmarshal(result.Error, &rejection) == nil && strings.TrimSpace(rejection.Message) != "" {
				return snapshot, ErrRejected
			}
		}
	}
	if id == "" || (headerID != "" && headerID != id) || (expected != "" && id != expected) {
		return uncertain, ErrUncertain
	}
	if result.Object != "audio.task" || result.Type != delivery.Type ||
		(result.Model != "" && result.Model != expectedModel(delivery.Type)) {
		return uncertain, ErrUncertain
	}
	snapshot.ProviderID = id
	if timeout {
		snapshot.Status = "in_progress"
		return snapshot, nil
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusCreated {
		return snapshot, ErrUncertain
	}
	if !statusValid {
		return snapshot, ErrUncertain
	}
	if len(result.Error) != 0 && string(result.Error) != "null" && status != "failed" {
		return snapshot, ErrUncertain
	}
	switch status {
	case "queued", "in_progress", "failed":
	case "completed":
		if common.Unmarshal(result.Data, &snapshot.data) != nil || len(snapshot.data) == 0 {
			return snapshot, ErrArtifact
		}
		if len(result.Metadata) != 0 && common.Unmarshal(result.Metadata, &snapshot.metadata) != nil {
			return snapshot, ErrArtifact
		}
	default:
		return snapshot, ErrUncertain
	}
	snapshot.Status = status
	return snapshot, nil
}

func expectedModel(kind string) string {
	if kind == "speech" {
		return "muse-tts"
	}
	return "muse-asr"
}
