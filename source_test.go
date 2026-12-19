package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
)

const projectPage = `---
description: Notes on the Marmot rollout
status: active
tags: [work, Planning]
---
# Marmot

The first paragraph is not the description here, since frontmatter sets one. #rollout

See [[Ideas/Backlog]] and [[Ideas/Backlog|the backlog]] and [[Missing Page]].

` + "```\n#not-a-tag [[Not A Link]]\n```\n"

const backlogPage = `# Backlog

Things to try next, in no particular order. #ideas #[[long tag]]

- [[Projects/Marmot]]
`

func testSpace(t *testing.T) *fakeSpace {
	return newFakeSpace(t, map[string]string{
		"Projects/Marmot.md":   projectPage,
		"Ideas/Backlog.md":     backlogPage,
		"index.md":             "Welcome to the space.\n",
		"_plug/core.plug.js":   "plug",
		"Library/Std/Tools.md": "# Library page",
		".hidden/secret.md":    "hidden",
		"CONFIG.md":            "```space-lua\nconfig.set{}\n```",
		"picture.png":          "png",
	})
}

func testConfig(f *fakeSpace) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"url": f.server.URL, "token": testToken}
}

func discover(t *testing.T, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	s := &Source{}
	if _, err := s.Validate(raw); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return s.Discover(context.Background(), raw)
}

func assetByName(t *testing.T, r *pluginsdk.DiscoveryResult, name string) pluginsdk.Asset {
	t.Helper()
	for _, a := range r.Assets {
		if *a.Name == name {
			return a
		}
	}
	t.Fatalf("no asset named %q", name)
	return pluginsdk.Asset{}
}

func TestDiscoverCataloguesOnlyNotePages(t *testing.T) {
	f := testSpace(t)
	result, err := discover(t, testConfig(f))
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	var names []string
	for _, a := range result.Assets {
		names = append(names, *a.Name)
	}
	slices.Sort(names)
	want := []string{"Ideas/Backlog", "Projects/Marmot", "index"}
	if !slices.Equal(names, want) {
		t.Errorf("assets = %v, want %v: plugs, Library, hidden files, CONFIG.md and non-Markdown files are skipped", names, want)
	}
	if len(f.badHeaders) > 0 {
		t.Errorf("requests without SilverBullet's sync header: %v", f.badHeaders)
	}
}

func TestDiscoverDescribesAPage(t *testing.T) {
	f := testSpace(t)
	result, err := discover(t, testConfig(f))
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	a := assetByName(t, result, "Projects/Marmot")
	if a.Type != "Page" || !slices.Equal(a.Providers, []string{"SilverBullet"}) {
		t.Errorf("type %q providers %v", a.Type, a.Providers)
	}
	wantMRN := pluginsdk.BaseConfig{}.AssetMRN("Page", "SilverBullet", "Projects", "Marmot")
	if *a.MRN != wantMRN {
		t.Errorf("MRN = %q, want %q", *a.MRN, wantMRN)
	}
	if a.Description == nil || *a.Description != "Notes on the Marmot rollout" {
		t.Errorf("description = %v, want the frontmatter description", a.Description)
	}
	for _, tag := range []string{"work", "planning", "rollout"} {
		if !slices.Contains(a.Tags, tag) {
			t.Errorf("tags %v lack %q", a.Tags, tag)
		}
	}
	if slices.Contains(a.Tags, "not-a-tag") {
		t.Errorf("a hashtag inside a code block became a tag: %v", a.Tags)
	}
	if a.Metadata["folder"] != "Projects" || a.Metadata["path"] != "Projects/Marmot.md" {
		t.Errorf("metadata = %v", a.Metadata)
	}
	if a.Metadata["last_modified"] != "2025-12-19T10:04:05.123Z" {
		t.Errorf("last_modified = %v", a.Metadata["last_modified"])
	}
	fm, _ := a.Metadata["frontmatter"].(map[string]any)
	if fm["status"] != "active" {
		t.Errorf("frontmatter = %v", a.Metadata["frontmatter"])
	}

	b := assetByName(t, result, "Ideas/Backlog")
	if b.Description == nil || !strings.HasPrefix(*b.Description, "Things to try next, in no particular order.") {
		t.Errorf("description = %v, want the first paragraph", b.Description)
	}
	if !slices.Contains(b.Tags, "ideas") || !slices.Contains(b.Tags, "long tag") {
		t.Errorf("tags = %v", b.Tags)
	}

	var doc string
	for _, d := range result.Documentation {
		if d.MRN == *a.MRN {
			doc = d.Content
		}
	}
	if !strings.HasPrefix(doc, "# Marmot") || strings.Contains(doc, "description:") {
		t.Errorf("documentation should be the page body without frontmatter, got %q", doc)
	}
}

func TestDiscoverLinksPagesThatExist(t *testing.T) {
	f := testSpace(t)
	result, err := discover(t, testConfig(f))
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	marmot := *assetByName(t, result, "Projects/Marmot").MRN
	backlog := *assetByName(t, result, "Ideas/Backlog").MRN
	var edges []string
	for _, e := range result.Lineage {
		if e.Type != "REFERENCES" {
			t.Errorf("edge type %q", e.Type)
		}
		edges = append(edges, e.Source+" -> "+e.Target)
	}
	slices.Sort(edges)
	want := []string{backlog + " -> " + marmot, marmot + " -> " + backlog}
	slices.Sort(want)
	if !slices.Equal(edges, want) {
		t.Errorf("edges = %v, want %v (one per linked pair, none to a missing page or a link in code)", edges, want)
	}
}

func TestDiscoverWithoutTokenSaysToSetOne(t *testing.T) {
	f := testSpace(t)
	_, err := discover(t, pluginsdk.RawConfig{"url": f.server.URL})
	if err == nil || !strings.Contains(err.Error(), "API token") {
		t.Fatalf("err = %v, want one saying to set an API token", err)
	}
}

func TestDiscoverWithWrongTokenSaysItWasRefused(t *testing.T) {
	f := testSpace(t)
	_, err := discover(t, pluginsdk.RawConfig{"url": f.server.URL, "token": "wrong"})
	if err == nil || !strings.Contains(err.Error(), "refused the API token") {
		t.Fatalf("err = %v, want one saying the token was refused", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Errorf("the error repeats the token: %v", err)
	}
}

func TestDiscoverRefusesAHugeFileList(t *testing.T) {
	f := testSpace(t)
	f.listing = []byte("[" + strings.Repeat(" ", maxListingBytes) + "]")
	_, err := discover(t, testConfig(f))
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want the file list refused as too large", err)
	}
}

func TestDiscoverSkipsTheContentOfAHugePage(t *testing.T) {
	f := newFakeSpace(t, map[string]string{"Big.md": strings.Repeat("x", maxPageBytes+1)})
	result, err := discover(t, testConfig(f))
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(result.Assets) != 1 || len(result.Documentation) != 0 {
		t.Errorf("got %d assets and %d documents, want the page catalogued without its content", len(result.Assets), len(result.Documentation))
	}
}

func TestDiscoverSaysWhenTheURLIsNotSilverBullet(t *testing.T) {
	f := testSpace(t)
	f.listing = []byte("<html>a web page</html>")
	_, err := discover(t, testConfig(f))
	if err == nil || !strings.Contains(err.Error(), "web page") {
		t.Fatalf("err = %v, want one saying the server answered with a web page", err)
	}
}

func TestPathProblem(t *testing.T) {
	for p, ok := range map[string]bool{
		"index.md": true, "Projects/My notes.md": true,
		"../etc.md": false, "/abs.md": false, "a//b.md": false, "a/./b.md": false, `a\b.md`: false,
		".hidden.md": false, "notes/.draft.md": false, "_plug/x.md": false, "Library/Std/A.md": false,
		"CONFIG.md": false, "picture.png": false, ".md": false, "notes.MD": false, "a\nb.md": false,
	} {
		if got := pathProblem(p) == ""; got != ok {
			t.Errorf("pathProblem(%q) allows = %v, want %v", p, got, ok)
		}
	}
}

func TestValidateRefusesABadURL(t *testing.T) {
	for _, u := range []string{"example.com", "ftp://example.com", "https://user:pass@example.com"} {
		if _, err := (&Source{}).Validate(pluginsdk.RawConfig{"url": u}); err == nil {
			t.Errorf("url %q was accepted", u)
		}
	}
}

// TestDiscoverOverTheWire builds the plugin and runs it over the same protocol Marmot uses, with its connections opened only where marmot-plugin.yaml allows, as Marmot's sandbox does.
func TestDiscoverOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := testSpace(t)
	permissions, err := pluginsdk.ParseManifest(manifest)
	if err != nil {
		t.Fatalf("marmot-plugin.yaml: %v", err)
	}
	config := testConfig(f)
	bin := plugintest.Build(t, ".").With(pluginsdk.OpenOptions{DialHandler: plugintest.Allow(permissions.Permissions, config)})

	result, err := bin.Discover(context.Background(), config)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(result.Assets) != 3 || len(result.Documentation) != 3 || len(result.Lineage) != 2 {
		t.Errorf("got %d assets, %d documents and %d edges, want 3, 3 and 2", len(result.Assets), len(result.Documentation), len(result.Lineage))
	}
}

func TestMetaComesFromTheManifest(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	meta, err := plugintest.Build(t, ".").Meta(context.Background())
	if err != nil {
		t.Fatalf("Meta: %v", err)
	}
	if meta.ID != "silverbullet" || meta.Name != "SilverBullet" || meta.Category != "knowledge" || meta.MarmotVersion == "" {
		t.Errorf("meta = %+v", meta)
	}
	if !meta.SupportsTools || len(meta.Tools) != 4 || meta.ToolsDigest != pluginsdk.ManifestDigest(toolSpecs()) {
		t.Errorf("tools = %v, digest %q", meta.Tools, meta.ToolsDigest)
	}
	if err := pluginsdk.ValidateConfigSpec(meta.ConfigSpec); err != nil {
		t.Errorf("config spec: %v", err)
	}
}
