package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var cloudflareAccountIDPattern = regexp.MustCompile("^[0-9a-fA-F]{32}$")

type CloudflareQuotaClient struct {
	AccountID string
	APIToken  string
	BaseURL   string
	HTTP      *http.Client
}

type CloudflareWorkerUsage struct {
	Requests       int64     `json:"requests"`
	Errors         int64     `json:"errors"`
	CPUTimeUS      int64     `json:"cpuTimeUs"`
	SampleInterval float64   `json:"sampleInterval"`
	Exact          bool      `json:"exact"`
	From           time.Time `json:"from"`
	To             time.Time `json:"to"`
	Source         string    `json:"source"`
}

type CloudflareBillableUsageRecord map[string]json.RawMessage

func (c CloudflareQuotaClient) endpoint(path string) (string, error) {
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = "https://api.cloudflare.com/client/v4"
	}
	u, err := url.Parse(base + path)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("invalid Cloudflare API base URL")
	}
	host := strings.ToLower(u.Hostname())
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Cloudflare API base URL must not contain a query or fragment")
	}
	if u.Scheme == "https" {
		if host != "api.cloudflare.com" || (u.Port() != "" && u.Port() != "443") {
			return "", errors.New("Cloudflare API host must be api.cloudflare.com")
		}
	} else {
		ip := net.ParseIP(host)
		loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
		if u.Scheme != "http" || !loopback {
			return "", errors.New("Cloudflare API base URL must use HTTPS; HTTP is permitted only for loopback tests")
		}
	}
	return u.String(), nil
}

func (c CloudflareQuotaClient) doJSON(ctx context.Context, method, target string, body any, dst any) error {
	if !cloudflareAccountIDPattern.MatchString(c.AccountID) || strings.TrimSpace(c.APIToken) == "" {
		return errors.New("Cloudflare account ID and read-only API token are required")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil { return err }
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil { return err }
	req.Header.Set("Authorization", "Bearer "+c.APIToken)
	req.Header.Set("Accept", "application/json")
	if body != nil { req.Header.Set("Content-Type", "application/json") }
	baseClient := c.HTTP
	if baseClient == nil { baseClient = &http.Client{Timeout: 8 * time.Second} }
	clientCopy := *baseClient
	// Never forward a read-only API token through an HTTP redirect.
	clientCopy.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := clientCopy.Do(req)
	if err != nil { return err }
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil { return err }
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Cloudflare API returned HTTP %d", resp.StatusCode)
	}
	var envelope struct {
		Success bool              `json:"success"`
		Errors  []json.RawMessage `json:"errors"`
		Result  json.RawMessage   `json:"result"`
		Data    json.RawMessage   `json:"data"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil { return errors.New("Cloudflare API returned invalid JSON") }
	if len(envelope.Errors) > 0 || (!envelope.Success && len(envelope.Result) == 0 && len(envelope.Data) == 0) {
		return errors.New("Cloudflare API reported an unsuccessful response")
	}
	result := envelope.Result
	if len(result) == 0 || string(result) == "null" { result = envelope.Data }
	if len(result) == 0 || string(result) == "null" { return errors.New("Cloudflare API response omitted result data") }
	return json.Unmarshal(result, dst)
}

// FetchWorkerUsage queries account-scoped Workers Analytics. Adaptive sampling
// is surfaced explicitly; callers must never treat sampled estimates as exact.
func (c CloudflareQuotaClient) FetchWorkerUsage(ctx context.Context, scriptName string, from, to time.Time) (CloudflareWorkerUsage, error) {
	var out CloudflareWorkerUsage
	if strings.TrimSpace(scriptName) == "" || !to.After(from) || to.Sub(from) > 48*time.Hour {
		return out, errors.New("invalid Worker usage query window or script name")
	}
	if !cloudflareAccountIDPattern.MatchString(c.AccountID) {
		return out, errors.New("invalid Cloudflare account ID")
	}
	query := `query BlueskiWorkerQuota($accountTag: string!, $scriptName: string!, $start: Time!, $end: Time!) {
		viewer {
			accounts(filter: { accountTag: $accountTag }) {
				workersInvocationsAdaptive(
					limit: 1
					filter: { scriptName: $scriptName, datetime_geq: $start, datetime_leq: $end }
				) {
					sum { requests errors cpuTimeUs }
					avg { sampleInterval }
				}
			}
		}
	}`
	body := map[string]any{
		"query": query,
		"variables": map[string]any{
			"accountTag": c.AccountID, "scriptName": scriptName,
			"start": from.UTC().Format(time.RFC3339), "end": to.UTC().Format(time.RFC3339),
		},
	}
	target, err := c.endpoint("/graphql")
	if err != nil { return out, err }
	var response struct {
		Viewer struct {
			Accounts []struct {
				Workers []struct {
					Sum struct {
						Requests  float64 `json:"requests"`
						Errors    float64 `json:"errors"`
						CPUTimeUS float64 `json:"cpuTimeUs"`
					} `json:"sum"`
					Avg struct {
						SampleInterval float64 `json:"sampleInterval"`
					} `json:"avg"`
				} `json:"workersInvocationsAdaptive"`
			} `json:"accounts"`
		} `json:"viewer"`
	}
	if err := c.doJSON(ctx, http.MethodPost, target, body, &response); err != nil { return out, err }
	if len(response.Viewer.Accounts) != 1 || len(response.Viewer.Accounts[0].Workers) != 1 {
		return out, errors.New("Cloudflare Workers Analytics returned no unique aggregate")
	}
	row := response.Viewer.Accounts[0].Workers[0]
	out.Requests, out.Errors, out.CPUTimeUS = int64(row.Sum.Requests), int64(row.Sum.Errors), int64(row.Sum.CPUTimeUS)
	out.SampleInterval = row.Avg.SampleInterval
	out.Exact = row.Avg.SampleInterval == 1
	out.From, out.To, out.Source = from.UTC(), to.UTC(), "cloudflare.graphql.workersInvocationsAdaptive"
	return out, nil
}

// FetchBillableUsage reads account billable-usage records for at most 31 days.
// Cloudflare updates these records daily; this method is for reconciliation,
// not real-time quota-exhaustion detection.
func (c CloudflareQuotaClient) FetchBillableUsage(ctx context.Context, from, to time.Time) ([]CloudflareBillableUsageRecord, error) {
	if from.IsZero() || to.IsZero() || to.Before(from) || to.Sub(from) > 31*24*time.Hour {
		return nil, errors.New("billable usage window must be valid and no longer than 31 days")
	}
	target, err := c.endpoint("/accounts/" + url.PathEscape(c.AccountID) + "/billable/usage")
	if err != nil { return nil, err }
	u, err := url.Parse(target)
	if err != nil { return nil, err }
	q := u.Query()
	q.Set("from", from.UTC().Format("2006-01-02"))
	q.Set("to", to.UTC().Format("2006-01-02"))
	u.RawQuery = q.Encode()
	var records []CloudflareBillableUsageRecord
	if err := c.doJSON(ctx, http.MethodGet, u.String(), nil, &records); err != nil { return nil, err }
	return records, nil
}
