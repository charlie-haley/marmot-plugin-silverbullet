# Marmot plugin template

A starting point for a [Marmot](https://github.com/marmotdata/marmot) community plugin: a Go module built on the [plugin SDK](https://github.com/marmotdata/plugin-sdk), with a working `Discover`, a `marmot-plugin.yaml` that declares what the plugin may connect to, a test that runs the built plugin the way Marmot does, and a release workflow that publishes a signed image anyone can install.

## Publish a plugin in five steps

[Create a community plugin](https://marmotdata.io/docs/Develop/create-community-plugin) walks through these steps in full, and the [plugin manifest reference](https://marmotdata.io/docs/Develop/plugin-manifest-reference) lists every permission `marmot-plugin.yaml` can declare.

1. **Create your repository from this template.** Select **Use this template**, and name the repository `marmot-plugin-<name>` in lower case, such as `marmot-plugin-snowflake`. Make it public. On the first push, the **Set up the plugin** workflow names the plugin after the repository, rewrites the module path, the manifest and the licence, and turns itself off; delete `.github/workflows/init.yml` afterwards.

2. **Write discovery.** Put your connector's settings in `Config` and its discovery in `Discover` in `source.go`. Make every connection with `pluginsdk.HTTPClient(ctx)`, or `pluginsdk.Dialer(ctx)` for other protocols, so the plugin works when Marmot runs it in its sandbox.

3. **Declare what it may do.** List every host the plugin connects to under `permissions.network` in `marmot-plugin.yaml`, and any capability beyond assets and lineage under `permissions.capabilities`. Marmot shows these to the administrator who installs the plugin, and the plugin can do nothing it does not declare. Then test:

   ```bash
   go test ./...
   ```

   The test builds the plugin and runs it over Marmot's protocol, opening its connections only where `marmot-plugin.yaml` allows, so a missing network rule fails here first.

   To run it in the same sandbox Marmot uses, against a pipeline file in the format `marmot ingest` takes, use the Marmot CLI:

   ```bash
   marmot plugins dev -c pipeline.yaml --dry-run
   ```

   It builds and runs the plugin again on every change, and names the line to add to `marmot-plugin.yaml` for each connection or file it refuses.

4. **Release.** Push a version tag:

   ```bash
   git tag v0.1.0
   git push origin v0.1.0
   ```

   The release workflow builds the plugin for Linux and macOS, pushes it to GitHub Container Registry, signs it and checks it. A failed check names a [check code](https://marmotdata.io/docs/Develop/plugin-manifest-reference#check-codes) and its fix. The first time, make the package public: open it from your repository's **Packages** list, then **Package settings**, **Change visibility**.

5. **List it in the plugin registry.** Add the `marmot-plugin` topic to the repository:

   ```bash
   gh repo edit --add-topic marmot-plugin
   ```

   The registry finds repositories with that topic, checks each release and lists it. Anyone can then install it with `marmot plugins install <owner>/<name>`. `marmot plugins status <owner>/<name>` shows the registry's result for each release.

## What is in it

| File | What |
|---|---|
| `main.go` | Embeds `marmot-plugin.yaml` and serves the plugin |
| `source.go` | The plugin's config and discovery |
| `source_test.go` | Tests that build the plugin and run it as Marmot does |
| `marmot-plugin.yaml` | Name, description and permissions |
| `.github/workflows/release.yml` | Releases each `v*` tag with the Marmot plugin release action |
| `.github/workflows/ci.yml` | Formatting, vet, tests and a build for every platform |
| `.github/dependabot.yml` | Keeps the actions and Go modules current |

## Building

We recommend building with `CGO_ENABLED=0`, which the release workflow does, so the plugin does not depend on the libraries of the machine it runs on. A plugin that needs cgo can build each platform itself and hand the binaries to the release action with its `binaries-dir` input.

## Licence

MIT, see [LICENSE](LICENSE). Replace it with the licence you want for your plugin.
