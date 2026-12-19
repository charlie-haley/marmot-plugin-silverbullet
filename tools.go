package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	kindPage pluginsdk.TargetKind = "silverbullet/page"

	toolReadPage   = "read_page"
	toolWritePage  = "write_page"
	toolAppendPage = "append_to_page"
	toolEditPage   = "edit_page"

	// maxEdits is how many replacements one edit_page call may make. Tool parameters are scalars only, so each edit is an old_N and new_N pair.
	maxEdits = 5
	// maxReadContent keeps read_page's answer under the SDK's cap on a read's output.
	maxReadContent = 200 << 10
	// maxDiffBytes caps the diff a plan shows.
	maxDiffBytes = 64 << 10
)

var (
	errBadPath = errors.New("not a page the plugin may change")
	errUnsafe  = errors.New("would add or change Space Lua")
	errNoMatch = errors.New("edit does not apply")
)

var (
	pathParam = pluginsdk.ToolParam{
		Name: "path", Description: "The page's file path in the space, ending in .md, such as Projects/Marmot.md. It is the path in the page asset's metadata",
		Type: pluginsdk.ParamString, Required: true, MaxLength: 512, Pattern: `.+\.md`,
	}
	expectedParam = pluginsdk.ToolParam{
		Name: "expected_last_modified", Description: "When the page last changed, as read_page or the page asset's last_modified metadata gave it, such as 2026-12-19T10:04:05.123Z. With it the tool refuses if anyone changed the page since",
		Type: pluginsdk.ParamString, MaxLength: 40, Pattern: `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})`,
	}
)

func editParams() []pluginsdk.ToolParam {
	var params []pluginsdk.ToolParam
	for i := 1; i <= maxEdits; i++ {
		params = append(params,
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("old_%d", i), Description: fmt.Sprintf("Exact text edit %d replaces, copied from the page as read_page returned it, which must occur exactly once in the page as it stands after the edits before it. Include enough of the surrounding lines to make it unique. It may span lines", i),
				Type: pluginsdk.ParamString, Required: i == 1, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
			},
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("new_%d", i), Description: fmt.Sprintf("Text that replaces old_%d, which may span lines. Empty deletes old_%d", i, i),
				Type: pluginsdk.ParamString, Required: i == 1, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
			},
		)
	}
	return params
}

// toolSpecs is the plugin's tool manifest: one read and three writes. The writes cannot be undone by the plugin, so they are irreversible and need approval as Marmot's rules for such changes say. None writes outside the pages discovery catalogues, and none adds Space Lua, which SilverBullet runs in the browser of everyone who opens the page.
func toolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolReadPage,
			Version: 1,
			Title:   "Read a SilverBullet page",
			Description: "Returns a page's current Markdown and when it last changed. Read a page before editing it, and copy the text to replace from here, " +
				"since the catalog's copy may be out of date.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{pathParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:    toolWritePage,
			Version: 1,
			Title:   "Create or replace a SilverBullet page",
			Description: "Creates a page, or replaces the whole of an existing one, with the Markdown given. To change part of a page, use edit_page or append_to_page instead. " +
				"Content may not add Space Lua blocks or ${...} expressions. The plugin cannot undo it.",
			Targets: []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				pathParam,
				{Name: "content", Description: "The page's whole new Markdown, frontmatter included", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				expectedParam,
			},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolAppendPage,
			Version:       1,
			Title:         "Append to a SilverBullet page",
			Description:   "Adds Markdown to the end of an existing page, on a new line. Content may not add Space Lua blocks or ${...} expressions. The plugin cannot undo it.",
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        []pluginsdk.ToolParam{pathParam, {Name: "content", Description: "Markdown to add at the end of the page", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true}, expectedParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:    toolEditPage,
			Version: 1,
			Title:   "Edit a SilverBullet page",
			Description: fmt.Sprintf("Makes up to %d exact text replacements in an existing page, in order, and saves them together. Call read_page first and copy each old_N from its content exactly, "+
				"with enough surrounding text that it occurs only once. If any old_N is missing or occurs more than once, nothing is written and the error names that edit. "+
				"Edits may not touch Space Lua blocks or ${...} expressions, nor add them. The plugin cannot undo it.", maxEdits),
			Targets:       []pluginsdk.TargetKind{kindPage},
			Params:        append(append([]pluginsdk.ToolParam{pathParam}, editParams()...), expectedParam),
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return toolSpecs() }

// change is what a write would do to one page.
type change struct {
	path    string
	before  *pageState
	after   string
	summary string
}

// precondition names the page state a plan looked at: a digest of its content, or "absent".
func precondition(st *pageState) string {
	if !st.exists {
		return "absent"
	}
	sum := sha256.Sum256([]byte(st.content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// prepare reads the page and works out the write without making it. PlanTool and ExecuteTool share it, so what runs is what was previewed.
func (s *Source) prepare(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*client, *change, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	p := req.StringParam("path")
	if why := pathProblem(p); why != "" {
		return nil, nil, fmt.Errorf("%s %s: %w", p, why, errBadPath)
	}
	c, err := newClient(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	st, err := c.read(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	if err := checkExpected(req.StringParam("expected_last_modified"), st, p); err != nil {
		return nil, nil, err
	}

	ch := &change{path: p, before: st}
	switch req.Tool {
	case toolWritePage:
		ch.after = req.StringParam("content")
		if err := checkSpaceLua("", ch.after); err != nil {
			return nil, nil, err
		}
		ch.summary = "Replace " + p
		if !st.exists {
			ch.summary = "Create " + p
		}
	case toolAppendPage:
		if !st.exists {
			return nil, nil, fmt.Errorf("%s does not exist; create it with write_page", p)
		}
		add := req.StringParam("content")
		ch.after = st.content
		if ch.after != "" && !strings.HasSuffix(ch.after, "\n") {
			ch.after += "\n"
		}
		ch.after += add
		if err := checkSpaceLua(st.content, ch.after); err != nil {
			return nil, nil, err
		}
		ch.summary = "Append to " + p
	case toolEditPage:
		if !st.exists {
			return nil, nil, fmt.Errorf("%s does not exist; create it with write_page", p)
		}
		after, n, err := applyEdits(st.content, req)
		if err != nil {
			return nil, nil, fmt.Errorf("editing %s: %w", p, err)
		}
		ch.after = after
		ch.summary = fmt.Sprintf("Make %d edit(s) to %s", n, p)
	default:
		return nil, nil, fmt.Errorf("tool %q is not a write", req.Tool)
	}
	if len(ch.after) > maxPageBytes {
		return nil, nil, fmt.Errorf("%s would be over %d KiB, the largest page the plugin writes", p, maxPageBytes>>10)
	}
	return c, ch, nil
}

// checkExpected refuses when the page changed after the caller last looked at it.
func checkExpected(expected string, st *pageState, p string) error {
	if expected == "" {
		return nil
	}
	want, err := time.Parse(time.RFC3339Nano, expected)
	if err != nil {
		return fmt.Errorf("expected_last_modified %q is not an RFC 3339 time", expected)
	}
	if !st.exists {
		return fmt.Errorf("%s no longer exists: %w", p, errStale)
	}
	if st.lastModified == 0 {
		return fmt.Errorf("SilverBullet did not say when %s last changed, so expected_last_modified cannot be checked; leave it out", p)
	}
	if st.lastModified != want.UnixMilli() {
		return fmt.Errorf("%s last changed at %s, not %s: %w", p, formatMillis(st.lastModified), formatMillis(want.UnixMilli()), errStale)
	}
	return nil
}

// applyEdits makes old_N to new_N replacements in order. Each old_N must occur exactly once in the text as the edits before it left it.
func applyEdits(text string, req pluginsdk.ToolRequest) (string, int, error) {
	n := 0
	for i := 1; i <= maxEdits; i++ {
		oldKey, newKey := fmt.Sprintf("old_%d", i), fmt.Sprintf("new_%d", i)
		_, hasOld := req.Params[oldKey]
		_, hasNew := req.Params[newKey]
		if !hasOld && !hasNew {
			continue
		}
		if hasOld != hasNew {
			return "", 0, fmt.Errorf("edit %d needs both %s and %s: %w", i, oldKey, newKey, errNoMatch)
		}
		old, repl := req.StringParam(oldKey), req.StringParam(newKey)
		if old == "" {
			return "", 0, fmt.Errorf("edit %d: %s is empty: %w", i, oldKey, errNoMatch)
		}
		switch count := strings.Count(text, old); count {
		case 0:
			return "", 0, fmt.Errorf("edit %d: %s does not occur in the page; read the page again and copy the text exactly: %w", i, oldKey, errNoMatch)
		case 1:
		default:
			return "", 0, fmt.Errorf("edit %d: %s occurs %d times; include more surrounding text so it occurs once: %w", i, oldKey, count, errNoMatch)
		}
		at := strings.Index(text, old)
		if overlapsSpaceLua(text, at, at+len(old)) {
			return "", 0, fmt.Errorf("edit %d touches a Space Lua block or expression: %w", i, errUnsafe)
		}
		next := text[:at] + repl + text[at+len(old):]
		if err := checkSpaceLua(text, next); err != nil {
			return "", 0, fmt.Errorf("edit %d: %w", i, err)
		}
		text = next
		n++
	}
	return text, n, nil
}

var (
	// spaceLuaBlock and spaceLuaExpr match what SilverBullet runs in the reader's browser: fenced space-lua, space-script and space-style blocks, and inline ${...} expressions.
	spaceLuaBlock = regexp.MustCompile("(?ms)^[ \t]*```[ \t]*space-(lua|script|style)\\b.*?(^[ \t]*```|\\z)")
	spaceLuaExpr  = regexp.MustCompile(`\$\{[^}]*(\}|\z)`)
	spaceMarkers  = []string{"space-lua", "space-script", "space-style", "${"}
)

func overlapsSpaceLua(text string, start, end int) bool {
	for _, re := range []*regexp.Regexp{spaceLuaBlock, spaceLuaExpr} {
		for _, m := range re.FindAllStringIndex(text, -1) {
			if start < m[1] && m[0] < end {
				return true
			}
		}
	}
	return false
}

// checkSpaceLua refuses a change that leaves more Space Lua markers than there were, however the new text is split.
func checkSpaceLua(before, after string) error {
	for _, m := range spaceMarkers {
		if strings.Count(after, m) > strings.Count(before, m) {
			return fmt.Errorf("the change adds %q: %w, which runs in the browser of everyone who opens the page", m, errUnsafe)
		}
	}
	return nil
}

type pageSummary struct {
	Exists bool   `json:"exists"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256,omitempty"`
}

func summarise(exists bool, content string) json.RawMessage {
	s := pageSummary{Exists: exists, Bytes: len(content)}
	if exists {
		sum := sha256.Sum256([]byte(content))
		s.SHA256 = hex.EncodeToString(sum[:])
	}
	data, _ := json.Marshal(s)
	return data
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	_, ch, err := s.prepare(ctx, raw, req)
	if err != nil {
		return nil, wireError(err)
	}
	plan := &pluginsdk.ToolPlan{
		Target:       "page/" + ch.path,
		TargetKind:   kindPage,
		Summary:      ch.summary,
		Before:       summarise(ch.before.exists, ch.before.content),
		After:        summarise(true, ch.after),
		Diff:         diff(ch.path, ch.before.content, ch.after),
		Precondition: precondition(ch.before),
	}
	if ch.before.content == ch.after {
		plan.Warnings = append(plan.Warnings, "the page already reads like this; nothing would change")
	}
	return plan, nil
}

// ExecuteTool runs read_page, or a write against the page state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolReadPage {
		res, err := s.readPage(ctx, raw, req)
		return res, wireError(err)
	}
	c, ch, err := s.prepare(ctx, raw, req)
	if err != nil {
		return nil, wireError(err)
	}
	if precondition(ch.before) != req.Precondition {
		return nil, wireError(fmt.Errorf("%s: %w", ch.path, errStale))
	}
	if err := c.write(ctx, ch.path, ch.after, ch.before); err != nil {
		return nil, wireError(err)
	}
	return &pluginsdk.ToolResult{
		Target:     "page/" + ch.path,
		TargetKind: kindPage,
		Summary:    ch.summary,
		Before:     summarise(ch.before.exists, ch.before.content),
		After:      summarise(true, ch.after),
	}, nil
}

func (s *Source) readPage(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	p := req.StringParam("path")
	if why := pathProblem(p); why != "" {
		return nil, fmt.Errorf("%s %s: %w", p, why, errBadPath)
	}
	c, err := newClient(ctx, config)
	if err != nil {
		return nil, err
	}
	st, err := c.read(ctx, p)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"path": p, "exists": st.exists}
	if st.exists {
		content, truncated := capBytes(st.content, maxReadContent)
		out["content"] = content
		out["truncated"] = truncated
		if st.lastModified > 0 {
			out["last_modified"] = formatMillis(st.lastModified)
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "page/" + p, TargetKind: kindPage, Summary: "Read " + p,
		Output: data,
		// Anyone who can edit the space wrote this text.
		Untrusted: true,
	}, nil
}

// diff renders a change as the lines that differ between the common start and end of the two texts.
func diff(p, before, after string) string {
	a, b := splitLines(before), splitLines(after)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n@@ -%d,%d +%d,%d @@\n", p, p, start+1, endA-start, start+1, endB-start)
	for _, l := range a[start:endA] {
		sb.WriteString("-" + l + "\n")
	}
	for _, l := range b[start:endB] {
		sb.WriteString("+" + l + "\n")
	}
	out, cut := capBytes(sb.String(), maxDiffBytes)
	if cut {
		out += "\n… diff cut short\n"
	}
	return out
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "read it again" from "not allowed" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	var he *httpError
	switch {
	case errors.Is(err, errStale):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errBadPath), errors.Is(err, errUnsafe), errors.Is(err, errNoMatch):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.As(err, &he):
		switch {
		case he.status == 401 || he.status == 403 || (he.status >= 300 && he.status < 400):
			return status.Error(codes.PermissionDenied, err.Error())
		case he.status == 404:
			return status.Error(codes.NotFound, err.Error())
		}
	}
	return err
}
