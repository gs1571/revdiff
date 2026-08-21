package diff

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalAdapter(t *testing.T) {
	root := t.TempDir()
	command := externalHelperCommand(t, root)
	a, err := NewExternalAdapter(command, root)
	require.NoError(t, err)
	assert.Equal(t, root, a.RepositoryRoot())
	assert.True(t, a.Supports(ExternalOpBlame))

	files, err := a.ChangedFiles("base", true)
	require.NoError(t, err)
	assert.Equal(t, []FileEntry{
		{Path: "new.go", OldPath: "old.go", Status: FileRenamed},
		{Path: "added.go", Status: FileAdded},
	}, files)

	lines, err := a.FileDiff(FileDiffRequest{Ref: "base", Path: "new.go", OldPath: "old.go", Staged: true, ContextLines: 3})
	require.NoError(t, err)
	require.Len(t, lines, 2)
	assert.Equal(t, ChangeRemove, lines[0].ChangeType)
	assert.Equal(t, "old", lines[0].Content)
	assert.Equal(t, ChangeAdd, lines[1].ChangeType)
	assert.Equal(t, "new", lines[1].Content)

	untracked, err := a.UntrackedFiles()
	require.NoError(t, err)
	assert.Equal(t, []string{"draft.txt"}, untracked)
	tracked, err := a.TrackedFiles()
	require.NoError(t, err)
	assert.Equal(t, []string{"added.go", "new.go"}, tracked)

	blame, err := a.FileBlame("base", "new.go", false)
	require.NoError(t, err)
	assert.Equal(t, "Ada", blame[1].Author)
	assert.Equal(t, 2026, blame[1].Time.Year())

	commits, err := a.CommitLog("base")
	require.NoError(t, err)
	require.Len(t, commits, 1)
	assert.Equal(t, "Authorred", commits[0].Author)
	assert.Equal(t, "subject", commits[0].Subject)

	target, err := a.DetectRef()
	require.NoError(t, err)
	assert.Equal(t, "feature", target.Branch)
	assert.Equal(t, "main", target.MainBranch)
	assert.Equal(t, "main", target.SuggestedRef)
}

func TestExternalAdapterFailsClosed(t *testing.T) {
	root := t.TempDir()
	command := externalHelperCommand(t, root)
	t.Setenv("REVDIFF_EXTERNAL_HELPER_FAIL", ExternalOpChangedFiles)
	a, err := NewExternalAdapter(command, root)
	require.NoError(t, err)
	_, err = a.ChangedFiles("", false)
	require.Error(t, err)
	assert.ErrorContains(t, err, "forced_failure")
}

func TestExternalAdapterRequiresCoreOperations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REVDIFF_EXTERNAL_HELPER_MINIMAL", "1")
	_, err := NewExternalAdapter(externalHelperCommand(t, root), root)
	require.Error(t, err)
	assert.ErrorContains(t, err, ExternalOpFileDiff)
}

func TestExternalAdapterRejectsUnknownStatus(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REVDIFF_EXTERNAL_HELPER_BAD_STATUS", "1")
	a, err := NewExternalAdapter(externalHelperCommand(t, root), root)
	require.NoError(t, err)
	_, err = a.ChangedFiles("", false)
	require.Error(t, err)
	assert.ErrorContains(t, err, "invalid file entry")
}

func externalHelperCommand(t *testing.T, root string) string {
	t.Helper()
	binary, err := os.Executable()
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "adapter dir")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	path := filepath.Join(dir, "adapter")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run '^TestExternalAdapterHelperProcess$'\n", binary)
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
	t.Setenv("GO_WANT_EXTERNAL_HELPER", "1")
	t.Setenv("REVDIFF_EXTERNAL_HELPER_ROOT", root)
	return path
}

func TestExternalAdapterHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_EXTERNAL_HELPER") != "1" {
		return
	}
	var req struct {
		ProtocolVersion int             `json:"protocol_version"`
		Operation       string          `json:"operation"`
		WorkDir         string          `json:"work_dir"`
		Parameters      json.RawMessage `json:"parameters"`
	}
	require.NoError(t, json.NewDecoder(os.Stdin).Decode(&req))
	require.Equal(t, ExternalProtocolVersion, req.ProtocolVersion)
	require.NotEmpty(t, req.WorkDir)
	if req.Operation == os.Getenv("REVDIFF_EXTERNAL_HELPER_FAIL") {
		writeExternalHelperResponse(t, nil, &externalError{Code: "forced_failure", Message: "requested by test"})
		os.Exit(0)
	}
	var result interface{}
	switch req.Operation {
	case ExternalOpCapabilities:
		operations := []string{ExternalOpChangedFiles}
		if os.Getenv("REVDIFF_EXTERNAL_HELPER_MINIMAL") == "" {
			operations = []string{ExternalOpChangedFiles, ExternalOpFileDiff, ExternalOpUntracked, ExternalOpTracked, ExternalOpBlame, ExternalOpCommitLog, ExternalOpDetectRef}
		}
		result = ExternalCapabilities{AdapterName: "test", DisplayName: "Test", RepositoryRoot: os.Getenv("REVDIFF_EXTERNAL_HELPER_ROOT"), ProtocolVersion: ExternalProtocolVersion, Operations: operations}
	case ExternalOpChangedFiles:
		status := FileAdded
		if os.Getenv("REVDIFF_EXTERNAL_HELPER_BAD_STATUS") != "" {
			status = FileStatus("X")
		}
		result = []map[string]interface{}{
			{"path": "new.go", "old_path": "old.go", "status": FileRenamed},
			{"path": "added.go", "status": status},
		}
	case ExternalOpFileDiff:
		result = map[string]interface{}{"diff": "@@ -1 +1 @@\n-old\n+new\n", "total_old_lines": 1}
	case ExternalOpUntracked:
		result = []string{"draft.txt"}
	case ExternalOpTracked:
		result = []string{"added.go", "new.go"}
	case ExternalOpBlame:
		result = []map[string]interface{}{{"line": 1, "author": "Ada", "time": time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}}
	case ExternalOpCommitLog:
		result = []CommitInfo{{Hash: "abc", Author: "Author\x1bred", Date: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Subject: "subject", Body: "body"}}
	case ExternalOpDetectRef:
		result = ExternalReviewTarget{Branch: "feature", MainBranch: "main", SuggestedRef: "main"}
	default:
		writeExternalHelperResponse(t, nil, &externalError{Code: "unknown_operation", Message: req.Operation})
		os.Exit(0)
	}
	writeExternalHelperResponse(t, result, nil)
	os.Exit(0)
}

func writeExternalHelperResponse(t *testing.T, result interface{}, protocolErr *externalError) {
	t.Helper()
	require.NoError(t, json.NewEncoder(os.Stdout).Encode(map[string]interface{}{
		"protocol_version": ExternalProtocolVersion,
		"result":           result,
		"error":            protocolErr,
	}))
}
