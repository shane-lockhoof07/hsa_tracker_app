// Package ocr reads receipts through the worker (service-ocr), choosing the
// provider and model with package ai and recording every call.
package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"time"

	"hsa-app/internal/ai"
)

// LineItem is one classified line of a receipt.
type LineItem struct {
	Description  string  `json:"description"`
	Amount       float64 `json:"amount"`
	HSAQualified bool    `json:"hsa_qualified"`
	Reason       string  `json:"reason"`
}

// Result is what the worker read.
type Result struct {
	Vendor       string     `json:"vendor"`
	Date         string     `json:"date"`   // MM/DD/YYYY
	Amount       float64    `json:"amount"` // the qualified portion
	HSAStatus    string     `json:"hsa_status"`
	HSAQualified bool       `json:"hsa_qualified"`
	ReceiptTotal *float64   `json:"receipt_total"`
	SalesTax     *float64   `json:"sales_tax"`
	LineItems    []LineItem `json:"line_items"`
	RawText      string     `json:"raw_text"`
	Confidence   *float64   `json:"confidence"`
}

// Reading is one call's outcome.
type Reading struct {
	Result        Result `json:"result"`
	Usage         struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Model         string `json:"model"`
	PromptVersion string `json:"prompt_version"`
	// Filled in by the runner:
	Tier       string `json:"-"`
	Kind       string `json:"-"`
	ProviderID *int64 `json:"-"`
	CostMicros int64  `json:"-"`
}

// WorkerError is a failed reading, with a short log-safe category.
type WorkerError struct {
	Class  string
	Status int
}

func (e *WorkerError) Error() string { return "receipt reading failed: " + e.Class }

// Refused: the model declined, or found nothing to read.
func (e *WorkerError) Refused() bool { return e.Class == "refused" || e.Class == "no_reading" }

// Busy: model-hub's GPU queue didn't get to the reading in time (it was busy,
// or the GPU machine was waking). Nothing is wrong; try again later.
func (e *WorkerError) Busy() bool { return e.Class == "queue_busy" }

// Client talks to the worker.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

// ClientTimeout covers the worker's longest wait (8 minutes, for a bulk
// reading queued on model-hub) and stays under the job lease (jobs.Lease,
// 10 minutes), so an overnight reading never outlives its claim.
const ClientTimeout = 9 * time.Minute

func NewClient(baseURL string) *Client {
	// Vision models can take a while; a local model longer still.
	return &Client{BaseURL: baseURL, HTTP: &http.Client{Timeout: ClientTimeout}}
}

func (c *Client) Read(ctx context.Context, spec ai.Spec, filename string, data []byte) (*Reading, error) {
	specJSON, _ := json.Marshal(spec)
	req, err := fileRequest(ctx, c.BaseURL+"/v1/read", filename, data, map[string]string{"spec": string(specJSON)})
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &WorkerError{Class: "worker_unreachable"}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Class string `json:"error_class"`
		}
		json.Unmarshal(raw, &e)
		if e.Class == "" {
			e.Class = fmt.Sprintf("worker_http_%d", resp.StatusCode)
		}
		return nil, &WorkerError{Class: e.Class, Status: resp.StatusCode}
	}
	var r Reading
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, &WorkerError{Class: "malformed_response"}
	}
	return &r, nil
}

// fileRequest is a multipart POST of data and fields. data is sent from where
// it is: copying a 20 MB receipt into the body would double what an upload
// needs.
func fileRequest(ctx context.Context, url, filename string, data []byte, fields map[string]string) (*http.Request, error) {
	form := &bytes.Buffer{}
	w := multipart.NewWriter(form)
	if _, err := w.CreateFormFile("file", filename); err != nil {
		return nil, err
	}
	at := form.Len() // data belongs here
	for k, v := range fields {
		w.WriteField(k, v)
	}
	w.Close()
	head, tail := form.Bytes()[:at], form.Bytes()[at:]
	body := func() (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(bytes.NewReader(head), bytes.NewReader(data), bytes.NewReader(tail))), nil
	}
	first, _ := body()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, first)
	if err != nil {
		return nil, err
	}
	req.ContentLength = int64(form.Len() + len(data))
	req.GetBody = body // lets the client retry on a connection that had gone
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req, nil
}

// Preview returns a small JPEG of a receipt photo of size bytes.
func (c *Client) Preview(ctx context.Context, photo io.Reader, size int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/preview", photo)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &WorkerError{Class: "worker_unreachable"}
	}
	defer resp.Body.Close()
	small, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || resp.StatusCode != http.StatusOK || !bytes.HasPrefix(small, []byte{0xFF, 0xD8, 0xFF}) {
		return nil, &WorkerError{Class: "no_preview", Status: resp.StatusCode}
	}
	return small, nil
}

// Test checks a key and model without reading anything.
func (c *Client) Test(ctx context.Context, spec ai.Spec) error {
	b, _ := json.Marshal(spec)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/test", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return &WorkerError{Class: "worker_unreachable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var e struct {
		Class string `json:"error_class"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&e)
	return &WorkerError{Class: e.Class, Status: resp.StatusCode}
}

// Worker is the worker client's interface, so tests can fake it.
type Worker interface {
	Read(ctx context.Context, spec ai.Spec, filename string, data []byte) (*Reading, error)
	Test(ctx context.Context, spec ai.Spec) error
}

// Who a reading is for (for accounting), and whether they are waiting.
type Who struct {
	UserID    string
	AccountID *int64
	ReceiptID *int64
	JobID     *int64
	// Interactive: a person is waiting for this reading (an upload). It
	// moves the reading up model-hub's GPU queue.
	Interactive bool
}

// Runner resolves settings, enforces the spend limit, calls the worker and
// records the call (success or not).
type Runner struct {
	AI     *ai.Store
	Worker Worker
	// CheckURL re-validates a provider URL at call time (DNS can change
	// after it was saved). Nil = ai.CheckBaseURL.
	CheckURL func(ctx context.Context, kind, url string) (string, error)
}

// Read reads a receipt with route's tier.
func (r *Runner) Read(ctx context.Context, who Who, route, tier, filename string, data []byte) (*Reading, error) {
	spec, err := r.AI.Resolve(ctx, route, tier)
	if err != nil {
		return nil, err
	}
	if spec.Kind == ai.KindAnthropic {
		if err := r.AI.CheckSpend(ctx, who.UserID); err != nil {
			return nil, err
		}
	}
	if spec.Kind == ai.KindModelHub {
		spec.Priority = ai.PriorityBulk
		if who.Interactive {
			spec.Priority = ai.PriorityInteractive
		}
	}
	if spec.BaseURL != "" {
		check := r.CheckURL
		if check == nil {
			check = ai.CheckBaseURL
		}
		if _, err := check(ctx, spec.Kind, spec.BaseURL); err != nil {
			return nil, fmt.Errorf("provider %s: %w", spec.ProviderName, err)
		}
	}
	start := time.Now()
	reading, err := r.Worker.Read(ctx, spec, filename, data)
	call := ai.Call{UserID: who.UserID, AccountID: who.AccountID, ReceiptID: who.ReceiptID, JobID: who.JobID,
		Route: route, Tier: tier, Kind: spec.Kind, Model: spec.Model, ProviderID: spec.ProviderID,
		LatencyMS: time.Since(start).Milliseconds()}
	if err != nil {
		var we *WorkerError
		call.ErrorClass = "error"
		if errors.As(err, &we) {
			call.ErrorClass = we.Class
		}
		r.AI.Record(ctx, call)
		return nil, err
	}
	call.OK, call.InputTokens, call.OutputTokens = true, reading.Usage.InputTokens, reading.Usage.OutputTokens
	if reading.Model != "" {
		call.Model = reading.Model // the model that actually answered (a fallback may have)
	}
	cost, recErr := r.AI.Record(ctx, call)
	reading.Tier, reading.Kind, reading.ProviderID, reading.CostMicros = tier, spec.Kind, spec.ProviderID, cost
	return reading, recErr
}
