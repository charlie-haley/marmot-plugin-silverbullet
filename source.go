package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider  = "SilverBullet"
	assetType = "Page"
	// edgeType links a page to a page it mentions with a [[wiki link]].
	edgeType        = "REFERENCES"
	defaultMaxPages = 10000
	// maxDocBytes caps the Markdown kept as one page's documentation, and maxDocTotal all of it in one run, so a large space stays well inside what Marmot accepts from one run.
	maxDocBytes = 256 << 10
	maxDocTotal = 128 << 20
)

// Config is what a pipeline sets for this plugin. Marmot builds its form from these fields.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL   string `json:"url" label:"URL" description:"The address of your SilverBullet server, such as https://notes.example.com. Include the port when it is not 443." validate:"required"`
	Token string `json:"token,omitempty" label:"API token" description:"An API token created in the SilverBullet dashboard. Leave it empty if your server has no sign-in." sensitive:"true"`

	MaxPages int `json:"max_pages,omitempty" label:"Most pages" description:"Stop after this many pages in one run." default:"10000" validate:"omitempty,min=1,max=100000"`
}

// Source discovers the pages of a SilverBullet space and offers tools that read and change them.
type Source struct {
	config *Config
}

func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("reading the config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, raw)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	u, err := url.Parse(config.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("url %q must be the http or https address of the SilverBullet server, such as https://notes.example.com", config.URL)
	}
	if u.User != nil {
		return nil, fmt.Errorf("url must not hold a user name or password; set an API token instead")
	}
	if config.MaxPages == 0 {
		config.MaxPages = defaultMaxPages
	}
	config.Token = strings.TrimSpace(config.Token)
	return config, nil
}

// Validate checks the config and fills in defaults; Marmot calls it before every Discover.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	s.config = config
	return raw, nil
}

// Discover returns one asset per Markdown page, its content as documentation and its wiki links as REFERENCES edges. Every request goes through pluginsdk.HTTPClient, so the plugin also works in Marmot's sandbox.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config := s.config
	if config == nil {
		var err error
		if config, err = loadConfig(raw); err != nil {
			return nil, err
		}
	}
	c, err := newClient(ctx, config)
	if err != nil {
		return nil, err
	}
	files, err := c.list(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })

	result := &pluginsdk.DiscoveryResult{}
	mrnOf := map[string]string{}     // lower-cased page name to MRN
	linksOf := map[string][]string{} // MRN to the page names it links to
	docTotal := 0
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if pathProblem(f.Name) != "" {
			continue
		}
		if len(result.Assets) == config.MaxPages {
			log.Printf("stopping at %d pages, the most pages setting", config.MaxPages)
			break
		}
		name := pageName(f.Name)
		mrn := config.AssetMRN(assetType, provider, strings.Split(name, "/")...)
		key := strings.ToLower(name)
		if _, dup := mrnOf[key]; dup {
			log.Printf("skipping %s: another page differs from it only in case", f.Name)
			continue
		}

		var pg *page
		if f.Size <= maxPageBytes {
			state, err := c.read(ctx, f.Name)
			if err != nil {
				return nil, err
			}
			if !state.exists {
				continue // deleted since the listing
			}
			pg = parsePage(state.content)
		} else {
			log.Printf("cataloguing %s without its content: it is over %d KiB", f.Name, maxPageBytes>>10)
		}

		asset := buildAsset(config, c, f, name, mrn, pg)
		result.Assets = append(result.Assets, asset)
		mrnOf[key] = mrn
		if pg == nil {
			continue
		}
		linksOf[mrn] = pg.links
		if doc := strings.TrimSpace(pg.body); doc != "" && docTotal < maxDocTotal {
			if cut, truncated := capBytes(doc, maxDocBytes); truncated {
				doc = cut + "\n\n*Cut short: the page is longer than Marmot keeps.*"
			}
			docTotal += len(doc)
			result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: doc, Source: provider})
		}
	}

	for _, a := range result.Assets {
		seen := map[string]bool{}
		for _, link := range linksOf[*a.MRN] {
			target, ok := mrnOf[strings.ToLower(link)]
			if !ok || target == *a.MRN || seen[target] {
				continue
			}
			seen[target] = true
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: *a.MRN, Target: target, Type: edgeType})
		}
	}
	return result, nil
}

func buildAsset(config *Config, c *client, f fileMeta, name, mrn string, pg *page) pluginsdk.Asset {
	pageURL := c.base.JoinPath(strings.Split(name, "/")...).String()
	metadata := map[string]any{
		"path":       f.Name,
		"size_bytes": f.Size,
		"url":        pageURL,
	}
	if folder := folderOf(f.Name); folder != "" {
		metadata["folder"] = folder
	}
	if f.LastModified > 0 {
		metadata["last_modified"] = formatMillis(f.LastModified)
	}
	if f.Created > 0 {
		metadata["created"] = formatMillis(f.Created)
	}
	if f.Perm != "" {
		metadata["permission"] = f.Perm
	}
	asset := pluginsdk.Asset{
		Name:          &name,
		MRN:           &mrn,
		Type:          assetType,
		Providers:     []string{provider},
		Metadata:      metadata,
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Open in SilverBullet", URL: pageURL}},
	}
	if pg == nil {
		return asset
	}
	if len(pg.frontmatter) > 0 {
		metadata["frontmatter"] = pg.frontmatter
	}
	if len(pg.links) > 0 {
		metadata["links"] = pg.links
	}
	if pg.description != "" {
		asset.Description = &pg.description
	}
	asset.Tags = pg.tags
	return asset
}

// formatMillis writes a SilverBullet timestamp as RFC 3339 in UTC to the millisecond, the form the tools take as expected_last_modified.
func formatMillis(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z07:00")
}
