package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

	resp, err := c.sdk.Models.GenerateContent(ctx, c.model, contents, cfg)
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
