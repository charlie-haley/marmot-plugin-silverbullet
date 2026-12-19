package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const notesPage = "# Notes\n\nStatus: draft\n\n## Open questions\n\n- Who owns it?\n- Who owns it?\n"

func toolSpace(t *testing.T) *fakeSpace {
	return newFakeSpace(t, map[string]string{
		"Notes.md": notesPage,
		"Lua.md":   "# Lua\n\n```space-lua\nprint('hi')\n```\n\nValue: ${1+1}\n",
	})
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: "task_run:1"}
}

// planAndExecute runs a write the way Marmot does: plan, then execute with the plan's precondition. Both go through the SDK's request checks first, as Serve does.
func planAndExecute(t *testing.T, f *fakeSpace, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult, error) {
	t.Helper()
	s := &Source{}
	raw := testConfig(f)
	if _, err := pluginsdk.CheckToolRequest(s.Tools(), req, false); err != nil {
		return nil, nil, err
	}
	plan, err := s.PlanTool(context.Background(), raw, req)
	if err != nil {
		return nil, nil, err
	}
	req.Precondition = plan.Precondition
	if _, err := pluginsdk.CheckToolRequest(s.Tools(), req, true); err != nil {
		return plan, nil, err
	}
	res, err := s.ExecuteTool(context.Background(), raw, req)
	return plan, res, err
}

func wantCode(t *testing.T, err error, code codes.Code, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %s", code)
	}
	if got := status.Code(err); got != code {
		t.Errorf("code = %s, want %s (%v)", got, code, err)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Errorf("error %q does not say %q", err, contains)
	}
}

func TestToolManifestIsValid(t *testing.T) {
	if err := pluginsdk.ValidateManifest(toolSpecs()); err != nil {
		t.Fatal(err)
	}
	for _, spec := range toolSpecs() {
		if spec.Name != toolReadPage && spec.ReadOnly() {
			t.Errorf("%s changes pages but is declared read-only", spec.Name)
		}
	}
}

func TestWritePageCreatesAPage(t *testing.T) {
	f := toolSpace(t)
	plan, res, err := planAndExecute(t, f, request(toolWritePage, map[string]any{"path": "Ideas/New idea.md", "content": "# New idea\n\nTry it.\n"}))
	if err != nil {
		t.Fatalf("write_page: %v", err)
	}
	if plan.Precondition != "absent" || !strings.Contains(plan.Diff, "+# New idea") {
		t.Errorf("plan = %+v", plan)
	}
	if got := f.content("Ideas/New idea.md"); got != "# New idea\n\nTry it.\n" {
		t.Errorf("page = %q", got)
	}
	if res.TargetKind != kindPage || !strings.HasPrefix(res.Summary, "Create") {
		t.Errorf("result = %+v", res)
	}
	if len(f.badHeaders) > 0 {
		t.Errorf("requests without SilverBullet's sync header: %v", f.badHeaders)
	}
}

func TestWritePageReplacesAPage(t *testing.T) {
	f := toolSpace(t)
	if _, _, err := planAndExecute(t, f, request(toolWritePage, map[string]any{"path": "Notes.md", "content": "# Notes\n\nDone.\n", "expected_last_modified": "2025-12-19T10:04:05.123Z"})); err != nil {
		t.Fatalf("write_page: %v", err)
	}
	if got := f.content("Notes.md"); got != "# Notes\n\nDone.\n" {
		t.Errorf("page = %q", got)
	}
}

func TestWritePageRefusesWhenLastModifiedDiffers(t *testing.T) {
	f := toolSpace(t)
	_, _, err := planAndExecute(t, f, request(toolWritePage, map[string]any{"path": "Notes.md", "content": "x", "expected_last_modified": "2025-12-19T09:00:00Z"}))
	wantCode(t, err, codes.FailedPrecondition, "changed since")
	if f.putCount() != 0 {
		t.Error("a page was written despite the conflict")
	}
}

func TestWriteRefusesWhenThePageChangedAfterThePlan(t *testing.T) {
	f := toolSpace(t)
	s := &Source{}
	req := request(toolAppendPage, map[string]any{"path": "Notes.md", "content": "- More"})
	plan, err := s.PlanTool(context.Background(), testConfig(f), req)
	if err != nil {
		t.Fatalf("PlanTool: %v", err)
	}
	f.set("Notes.md", notesPage+"- Someone else's line\n")
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), testConfig(f), req)
	wantCode(t, err, codes.FailedPrecondition, "changed since")
	if f.putCount() != 0 {
		t.Error("a page was written after it changed under the plan")
	}
}

func TestWriteToolsRefuseBadPaths(t *testing.T) {
	f := toolSpace(t)
	for _, p := range []string{"../outside.md", "_plug/x.md", "Library/Std/A.md", ".hidden.md", "CONFIG.md", "/abs.md", "a/../b.md"} {
		_, _, err := planAndExecute(t, f, request(toolWritePage, map[string]any{"path": p, "content": "x"}))
		if err == nil {
			t.Errorf("%s was accepted", p)
			continue
		}
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: code %s (%v)", p, status.Code(err), err)
		}
	}
	// A path that is not Markdown fails the manifest's pattern before the plugin sees it.
	if _, err := pluginsdk.CheckToolRequest(toolSpecs(), request(toolWritePage, map[string]any{"path": "picture.png", "content": "x"}), false); err == nil {
		t.Error("a .png path passed the manifest")
	}
	if f.requests != 0 || f.putCount() != 0 {
		t.Errorf("%d requests reached SilverBullet for refused paths", f.requests)
	}
}

func TestWriteToolsRefuseOversizedContent(t *testing.T) {
	big := strings.Repeat("x", pluginsdk.MaxStringParamLength+1)
	if _, err := pluginsdk.CheckToolRequest(toolSpecs(), request(toolWritePage, map[string]any{"path": "a.md", "content": big}), false); err == nil {
		t.Error("content over the parameter cap was accepted")
	}
}

func TestWriteToolsRefuseSpaceLua(t *testing.T) {
	f := toolSpace(t)
	for name, req := range map[string]pluginsdk.ToolRequest{
		"block":      request(toolWritePage, map[string]any{"path": "x.md", "content": "```space-lua\nos.exit()\n```"}),
		"expression": request(toolAppendPage, map[string]any{"path": "Notes.md", "content": "${evil()}"}),
		"split":      request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "Status: draft", "new_1": "$", "old_2": "$\n", "new_2": "${x}\n"}),
		"inside":     request(toolEditPage, map[string]any{"path": "Lua.md", "old_1": "print('hi')", "new_1": "print('bye')"}),
	} {
		_, _, err := planAndExecute(t, f, req)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), "Space Lua") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.putCount() != 0 {
		t.Error("a page with new Space Lua was written")
	}
}

func TestAppendToPage(t *testing.T) {
	f := toolSpace(t)
	plan, _, err := planAndExecute(t, f, request(toolAppendPage, map[string]any{"path": "Notes.md", "content": "- When does it ship?\n"}))
	if err != nil {
		t.Fatalf("append_to_page: %v", err)
	}
	if got := f.content("Notes.md"); got != notesPage+"- When does it ship?\n" {
		t.Errorf("page = %q", got)
	}
	if !strings.Contains(plan.Diff, "+- When does it ship?") || strings.Contains(plan.Diff, "-# Notes") {
		t.Errorf("diff should show only the added line:\n%s", plan.Diff)
	}
}

func TestAppendAddsANewlineFirst(t *testing.T) {
	f := newFakeSpace(t, map[string]string{"a.md": "no newline"})
	if _, _, err := planAndExecute(t, f, request(toolAppendPage, map[string]any{"path": "a.md", "content": "next"})); err != nil {
		t.Fatal(err)
	}
	if got := f.content("a.md"); got != "no newline\nnext" {
		t.Errorf("page = %q", got)
	}
}

func TestAppendRefusesAMissingPage(t *testing.T) {
	f := toolSpace(t)
	_, _, err := planAndExecute(t, f, request(toolAppendPage, map[string]any{"path": "Nope.md", "content": "x"}))
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditPageSingleEdit(t *testing.T) {
	f := toolSpace(t)
	if _, _, err := planAndExecute(t, f, request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "Status: draft", "new_1": "Status: final"})); err != nil {
		t.Fatalf("edit_page: %v", err)
	}
	if got := f.content("Notes.md"); got != strings.Replace(notesPage, "Status: draft", "Status: final", 1) {
		t.Errorf("page = %q", got)
	}
}

func TestEditPageAppliesEditsInOrder(t *testing.T) {
	f := toolSpace(t)
	// Edit 2 matches text edit 1 wrote, so it only applies after it.
	_, _, err := planAndExecute(t, f, request(toolEditPage, map[string]any{
		"path":  "Notes.md",
		"old_1": "Status: draft", "new_1": "Status: in review",
		"old_2": "in review", "new_2": "in review by Sam",
		"old_3": "## Open questions\n\n- Who owns it?\n", "new_3": "## Open questions\n\n- Who owns it? Sam\n",
	}))
	if err != nil {
		t.Fatalf("edit_page: %v", err)
	}
	want := "# Notes\n\nStatus: in review by Sam\n\n## Open questions\n\n- Who owns it? Sam\n- Who owns it?\n"
	if got := f.content("Notes.md"); got != want {
		t.Errorf("page = %q, want %q", got, want)
	}
}

func TestEditPageDeletes(t *testing.T) {
	f := toolSpace(t)
	if _, _, err := planAndExecute(t, f, request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "Status: draft\n\n", "new_1": ""})); err != nil {
		t.Fatalf("edit_page: %v", err)
	}
	if got := f.content("Notes.md"); strings.Contains(got, "Status") {
		t.Errorf("page = %q, want the status line gone", got)
	}
}

func TestEditPageFailsWithoutAMatchAndWritesNothing(t *testing.T) {
	f := toolSpace(t)
	_, _, err := planAndExecute(t, f, request(toolEditPage, map[string]any{
		"path":  "Notes.md",
		"old_1": "Status: draft", "new_1": "Status: final",
		"old_2": "Not in the page", "new_2": "x",
	}))
	wantCode(t, err, codes.InvalidArgument, "edit 2")
	if !strings.Contains(err.Error(), "does not occur") {
		t.Errorf("err = %v", err)
	}
	if f.putCount() != 0 || f.content("Notes.md") != notesPage {
		t.Error("the page changed although an edit failed")
	}
}

func TestEditPageFailsOnTwoMatchesAndWritesNothing(t *testing.T) {
	f := toolSpace(t)
	_, _, err := planAndExecute(t, f, request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "- Who owns it?", "new_1": "- Owner: Sam"}))
	wantCode(t, err, codes.InvalidArgument, "edit 1")
	if !strings.Contains(err.Error(), "occurs 2 times") {
		t.Errorf("err = %v", err)
	}
	if f.putCount() != 0 {
		t.Error("the page was written although an edit matched twice")
	}
}

func TestEditPageRefusesWhenLastModifiedDiffers(t *testing.T) {
	f := toolSpace(t)
	_, _, err := planAndExecute(t, f, request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "draft", "new_1": "final", "expected_last_modified": "2026-01-01T00:00:00Z"}))
	wantCode(t, err, codes.FailedPrecondition, "changed since")
	if f.putCount() != 0 {
		t.Error("the page was written despite the conflict")
	}
}

func TestEditPageNeedsBothHalvesOfAnEdit(t *testing.T) {
	f := toolSpace(t)
	_, _, err := planAndExecute(t, f, request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "draft", "new_1": "final", "old_2": "Notes"}))
	wantCode(t, err, codes.InvalidArgument, "edit 2 needs both")
}

func TestToolsSendTheToken(t *testing.T) {
	f := toolSpace(t)
	raw := pluginsdk.RawConfig{"url": f.server.URL, "token": "wrong"}
	req := request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "draft", "new_1": "final"})
	_, err := (&Source{}).PlanTool(context.Background(), raw, req)
	wantCode(t, err, codes.PermissionDenied, "refused the API token")
	// With the right token the fake server answers, which it does only to "Authorization: Bearer <token>".
	if _, _, err := planAndExecute(t, f, req); err != nil {
		t.Fatalf("with the token: %v", err)
	}
}

func TestToolsSurfaceServerErrors(t *testing.T) {
	f := toolSpace(t)
	f.server.Close()
	_, err := (&Source{}).PlanTool(context.Background(), testConfig(f), request(toolAppendPage, map[string]any{"path": "Notes.md", "content": "x"}))
	if err == nil || !strings.Contains(err.Error(), "reaching SilverBullet") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadPage(t *testing.T) {
	f := toolSpace(t)
	req := request(toolReadPage, map[string]any{"path": "Notes.md"})
	if _, err := pluginsdk.CheckToolRequest(toolSpecs(), req, true); err != nil {
		t.Fatal(err)
	}
	res, err := (&Source{}).ExecuteTool(context.Background(), testConfig(f), req)
	if err != nil {
		t.Fatalf("read_page: %v", err)
	}
	var out struct {
		Content      string `json:"content"`
		LastModified string `json:"last_modified"`
		Exists       bool   `json:"exists"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Exists || out.Content != notesPage || out.LastModified != "2025-12-19T10:04:05.123Z" || !res.Untrusted {
		t.Errorf("read_page = %s (untrusted %v)", res.Output, res.Untrusted)
	}
	if f.putCount() != 0 {
		t.Error("read_page wrote")
	}
}

// TestToolsOverTheWire plans and executes edit_page through the built binary, so Serve's own checks on the manifest, the request and the precondition all run.
func TestToolsOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := toolSpace(t)
	permissions, err := pluginsdk.ParseManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	config := testConfig(f)
	bin := plugintest.Build(t, ".").With(pluginsdk.OpenOptions{DialHandler: plugintest.Allow(permissions.Permissions, config)})
	ctx := context.Background()
	req := request(toolEditPage, map[string]any{"path": "Notes.md", "old_1": "Status: draft", "new_1": "Status: final"})

	if _, err := bin.ExecuteTool(ctx, config, req); err == nil {
		t.Error("an execute without a plan's precondition was accepted")
	}
	plan, err := bin.PlanTool(ctx, config, req)
	if err != nil {
		t.Fatalf("PlanTool: %v", err)
	}
	req.Precondition = plan.Precondition
	if _, err := bin.ExecuteTool(ctx, config, req); err != nil {
		t.Fatalf("ExecuteTool: %v", err)
	}
	if !strings.Contains(f.content("Notes.md"), "Status: final") {
		t.Errorf("page = %q", f.content("Notes.md"))
	}
}
