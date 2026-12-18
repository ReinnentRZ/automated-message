package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"google.golang.org/genai"
)

// Client wraps the official Google GenAI SDK configured strictly for structured
// parsing and multimodal vision tasks.
type Client struct {
	sdk        *genai.Client
	model      string
	storeName  string
	catalogURL string
}

// SetStoreBranding configures dynamic white-label store identity and catalog URL
// used in Gemini system instructions.
func (c *Client) SetStoreBranding(storeName, catalogURL string) {
	if c == nil {
		return
	}
	if s := strings.TrimSpace(storeName); s != "" {
		c.storeName = s
	}
	c.catalogURL = strings.TrimSpace(catalogURL)
}

// NewClient initializes a Gemini API client using google.golang.org/genai.
func NewClient(ctx context.Context, apiKey, model string) (*Client, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("gemini api key must not be empty")
	}
	if strings.TrimSpace(model) == "" {
		model = "gemini-3.5-flash-lite"
	}

	sdkClient, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  apiKey,
		Backend: genai.BackendGeminiAPI,
	})
	if err != nil {
		return nil, fmt.Errorf("create genai client: %w", err)
	}

	return &Client{
		sdk:   sdkClient,
		model: model,
	}, nil
}

// generateStructuredJSON sends a request with strict JSON schema output and unmarshals
// the response into target.
func (c *Client) generateStructuredJSON(
	ctx context.Context,
	systemPrompt string,
	parts []*genai.Part,
	schema *genai.Schema,
	target any,
) error {
	temp := float32(0.0)
	cfg := &genai.GenerateContentConfig{
		Temperature:      &temp,
		ResponseMIMEType: "application/json",
		ResponseSchema:   schema,
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{genai.NewPartFromText(systemPrompt)},
		},
	}

	contents := []*genai.Content{
		{
			Role:  genai.RoleUser,
			Parts: parts,
		},
	}

	var resp *genai.GenerateContentResponse
	err := callWithRetry(ctx, 2, 1200*time.Millisecond, func() error {
		var callErr error
		resp, callErr = c.sdk.Models.GenerateContent(ctx, c.model, contents, cfg)
		return callErr
	})
	if err != nil {
		return fmt.Errorf("gemini GenerateContent (%s): %w", c.model, err)
	}

	raw := strings.TrimSpace(resp.Text())
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	raw = strings.TrimSpace(raw)

	if raw == "" {
		return fmt.Errorf("gemini returned empty structured response")
	}

	if err := json.Unmarshal([]byte(raw), target); err != nil {
		return fmt.Errorf("unmarshal gemini json (%s): %w", raw, err)
	}
	return nil
}

func isTransientGeminiError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"503",
		"429",
		"unavailable",
		"resource_exhausted",
		"high demand",
		"temporarily",
		"timeout",
		"deadline exceeded",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func callWithRetry(ctx context.Context, maxRetries int, baseDelay time.Duration, fn func() error) error {
	var err error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		err = fn()
		if err == nil {
			return nil
		}
		if attempt == maxRetries || !isTransientGeminiError(err) {
			return err
		}
		wait := baseDelay * time.Duration(attempt+1)
		log.Printf("[Gemini] transient error (attempt %d/%d), retrying in %v: %v", attempt+1, maxRetries+1, wait, err)

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return err
}
