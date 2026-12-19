package main

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/url"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Config is what a pipeline sets for this plugin. Marmot builds its form from these fields.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	URL string `json:"url" label:"URL" description:"The address of the web service to catalog, such as https://example.com." validate:"required"`
}

// Source discovers what the plugin catalogs.
type Source struct {
	config *Config
}

// Validate checks the config and fills in defaults; Marmot calls it before every Discover.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("reading the config: %w", err)
	}
	u, err := url.Parse(config.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("url %q must be an http or https address, such as https://example.com", config.URL)
	}
	s.config = config
	return raw, nil
}

// Discover returns one asset for the web service. Every connection goes through pluginsdk.HTTPClient (or pluginsdk.Dialer for other protocols), so the plugin also works when Marmot runs it in its sandbox and opens its connections for it.
func (s *Source) Discover(ctx context.Context, _ pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.config.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := pluginsdk.HTTPClient(ctx).Do(req)
	if err != nil {
		return nil, fmt.Errorf("reaching %s: %w", s.config.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s answered %s", s.config.URL, resp.Status)
	}

	u, _ := url.Parse(s.config.URL)
	name := u.Host
	description := "Web service at " + s.config.URL
	mrn := s.config.AssetMRN("Service", "silverbullet", u.Host)
	metadata := map[string]any{"url": s.config.URL}
	if mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err == nil {
		metadata["content_type"] = mediaType
	}
	return &pluginsdk.DiscoveryResult{
		Assets: []pluginsdk.Asset{{
			Name:        &name,
			MRN:         &mrn,
			Type:        "Service",
			Providers:   []string{"silverbullet"},
			Description: &description,
			Metadata:    metadata,
		}},
	}, nil
}
