// Command marmot-plugin-silverbullet is a Marmot plugin.
package main

import (
	_ "embed"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// manifest is marmot-plugin.yaml, built into the binary so the permissions Marmot shows are the ones the plugin runs with.
//
//go:embed marmot-plugin.yaml
var manifest []byte

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:     pluginsdk.Meta{ConfigSpec: pluginsdk.GenerateConfigSpec(Config{})},
		Source:   &Source{},
		Manifest: manifest,
	})
}
