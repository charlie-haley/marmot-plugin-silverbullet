package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
)

// TestDiscover builds the plugin and runs it over the same protocol Marmot uses, with its connections opened only where marmot-plugin.yaml allows, as Marmot's sandbox does.
func TestDiscover(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html></html>"))
	}))
	defer server.Close()

	permissions, err := pluginsdk.ParseManifest(manifest)
	if err != nil {
		t.Fatalf("marmot-plugin.yaml: %v", err)
	}
	config := pluginsdk.RawConfig{"url": server.URL}
	bin := plugintest.Build(t, ".").With(pluginsdk.OpenOptions{DialHandler: plugintest.Allow(permissions.Permissions, config)})

	result, err := bin.Discover(context.Background(), config)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(result.Assets) != 1 {
		t.Fatalf("got %d assets, want 1", len(result.Assets))
	}
	asset := result.Assets[0]
	if asset.Type != "Service" || asset.Metadata["content_type"] != "text/html" {
		t.Errorf("asset = %+v", asset)
	}
}

func TestValidateRefusesABadURL(t *testing.T) {
	bin := plugintest.Build(t, ".")
	if _, err := bin.Validate(context.Background(), pluginsdk.RawConfig{"url": "example.com"}); err == nil {
		t.Error("a URL without a scheme was accepted")
	}
}

func TestMetaComesFromTheManifest(t *testing.T) {
	meta, err := plugintest.Build(t, ".").Meta(context.Background())
	if err != nil {
		t.Fatalf("Meta: %v", err)
	}
	if meta.ID != "silverbullet" || meta.MarmotVersion == "" || meta.Permissions == nil || len(meta.Permissions.Network) != 1 {
		t.Errorf("meta = %+v", meta)
	}
}
