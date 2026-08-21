package diff

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const ExternalProtocolVersion = 1

const (
	ExternalOpCapabilities = "capabilities"
	ExternalOpChangedFiles = "changed_files"
	ExternalOpFileDiff     = "file_diff"
	ExternalOpUntracked    = "untracked_files"
	ExternalOpTracked      = "tracked_files"
	ExternalOpBlame        = "blame"
	ExternalOpCommitLog    = "commit_log"
	ExternalOpDetectRef    = "detect_ref"
)

type ExternalCapabilities struct {
	AdapterName     string   `json:"adapter_name"`
	DisplayName     string   `json:"display_name"`
	RepositoryRoot  string   `json:"repository_root"`
	ProtocolVersion int      `json:"protocol_version"`
	Operations      []string `json:"operations"`
}

type ExternalReviewTarget struct {
	Branch         string `json:"branch"`
	MainBranch     string `json:"main_branch"`
	IsMain         bool   `json:"is_main"`
	HasUncommitted bool   `json:"has_uncommitted"`
	HasStagedOnly  bool   `json:"has_staged_only"`
	SuggestedRef   string `json:"suggested_ref"`
	UseStaged      bool   `json:"use_staged"`
	NeedsAsk       bool   `json:"needs_ask"`
}

type externalRequest struct {
	ProtocolVersion int         `json:"protocol_version"`
	Operation       string      `json:"operation"`
	WorkDir         string      `json:"work_dir"`
	Parameters      interface{} `json:"parameters"`
}

type externalResponse struct {
	ProtocolVersion int             `json:"protocol_version"`
	Result          json.RawMessage `json:"result"`
	Error           *externalError  `json:"error,omitempty"`
}

type externalError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ExternalAdapter struct {
	command    string
	workDir    string
	root       string
	operations map[string]bool
}

func NewExternalAdapter(command, workDir string) (*ExternalAdapter, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil, errors.New("external VCS adapter command is empty")
	}
	resolved, err := exec.LookPath(command)
	if err != nil {
		return nil, fmt.Errorf("resolve external VCS adapter %q: %w", command, err)
	}
	if !filepath.IsAbs(resolved) {
		resolved, err = filepath.Abs(resolved)
		if err != nil {
			return nil, fmt.Errorf("resolve external VCS adapter path: %w", err)
		}
	}
	a := &ExternalAdapter{command: resolved, workDir: workDir}
	var caps ExternalCapabilities
	if err := a.call(ExternalOpCapabilities, struct{}{}, &caps); err != nil {
		return nil, err
	}
	if caps.ProtocolVersion != ExternalProtocolVersion {
		return nil, fmt.Errorf("external VCS adapter protocol version %d is unsupported", caps.ProtocolVersion)
	}
	if caps.AdapterName == "" || caps.RepositoryRoot == "" {
		return nil, errors.New("external VCS adapter capabilities require adapter_name and repository_root")
	}
	a.root = caps.RepositoryRoot
	a.operations = make(map[string]bool, len(caps.Operations))
	for _, op := range caps.Operations {
		a.operations[op] = true
	}
	for _, op := range []string{ExternalOpChangedFiles, ExternalOpFileDiff} {
		if !a.operations[op] {
			return nil, fmt.Errorf("external VCS adapter does not support required operation %q", op)
		}
	}
	return a, nil
}

func (a *ExternalAdapter) RepositoryRoot() string { return a.root }

func (a *ExternalAdapter) Supports(operation string) bool { return a.operations[operation] }

func (a *ExternalAdapter) ChangedFiles(ref string, staged bool) ([]FileEntry, error) {
	var result []struct {
		Path    string     `json:"path"`
		OldPath string     `json:"old_path"`
		Status  FileStatus `json:"status"`
	}
	err := a.call(ExternalOpChangedFiles, map[string]interface{}{"ref": ref, "staged": staged}, &result)
	if err != nil {
		return nil, err
	}
	out := make([]FileEntry, 0, len(result))
	for _, entry := range result {
		if entry.Path == "" || !validExternalStatus(entry.Status) {
			return nil, fmt.Errorf("external VCS adapter returned invalid file entry for %q", entry.Path)
		}
		out = append(out, FileEntry{Path: entry.Path, OldPath: entry.OldPath, Status: entry.Status})
	}
	return out, nil
}

func (a *ExternalAdapter) FileDiff(req FileDiffRequest) ([]DiffLine, error) {
	var result struct {
		Diff          string `json:"diff"`
		TotalOldLines int    `json:"total_old_lines"`
	}
	parameters := struct {
		Ref          string `json:"ref"`
		Path         string `json:"path"`
		OldPath      string `json:"old_path"`
		Staged       bool   `json:"staged"`
		ContextLines int    `json:"context_lines"`
	}{req.Ref, req.Path, req.OldPath, req.Staged, req.ContextLines}
	if err := a.call(ExternalOpFileDiff, parameters, &result); err != nil {
		return nil, err
	}
	return parseUnifiedDiff(result.Diff, result.TotalOldLines)
}

func (a *ExternalAdapter) UntrackedFiles() ([]string, error) {
	var result []string
	if err := a.callSupported(ExternalOpUntracked, struct{}{}, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (a *ExternalAdapter) TrackedFiles() ([]string, error) {
	var result []string
	if err := a.callSupported(ExternalOpTracked, struct{}{}, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (a *ExternalAdapter) FileBlame(ref, file string, staged bool) (map[int]BlameLine, error) {
	var result []struct {
		Line   int       `json:"line"`
		Author string    `json:"author"`
		Time   time.Time `json:"time"`
	}
	if err := a.callSupported(ExternalOpBlame, map[string]interface{}{"ref": ref, "file": file, "staged": staged}, &result); err != nil {
		return nil, err
	}
	out := make(map[int]BlameLine, len(result))
	for _, line := range result {
		if line.Line <= 0 {
			return nil, fmt.Errorf("external VCS adapter returned invalid blame line %d", line.Line)
		}
		out[line.Line] = BlameLine{Author: SanitizeCommitText(line.Author), Time: line.Time}
	}
	return out, nil
}

func (a *ExternalAdapter) CommitLog(ref string) ([]CommitInfo, error) {
	var result []CommitInfo
	if err := a.callSupported(ExternalOpCommitLog, map[string]string{"ref": ref}, &result); err != nil {
		return nil, err
	}
	if len(result) > MaxCommits {
		result = result[:MaxCommits]
	}
	for i := range result {
		result[i].Author = SanitizeCommitText(result[i].Author)
		result[i].Subject = SanitizeCommitText(result[i].Subject)
		result[i].Body = SanitizeCommitText(result[i].Body)
	}
	return result, nil
}

func (a *ExternalAdapter) DetectRef() (ExternalReviewTarget, error) {
	var result ExternalReviewTarget
	err := a.callSupported(ExternalOpDetectRef, struct{}{}, &result)
	return result, err
}

func (a *ExternalAdapter) callSupported(operation string, parameters, result interface{}) error {
	if !a.Supports(operation) {
		return fmt.Errorf("external VCS adapter does not support operation %q", operation)
	}
	return a.call(operation, parameters, result)
}

func (a *ExternalAdapter) call(operation string, parameters, result interface{}) error {
	req, err := json.Marshal(externalRequest{
		ProtocolVersion: ExternalProtocolVersion,
		Operation:       operation,
		WorkDir:         a.workDir,
		Parameters:      parameters,
	})
	if err != nil {
		return fmt.Errorf("encode external VCS adapter request: %w", err)
	}
	cmd := exec.CommandContext(context.Background(), a.command) //nolint:gosec // resolved executable, never passed through a shell
	cmd.Dir = a.workDir
	cmd.Stdin = bytes.NewReader(req)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		diagnostic := strings.TrimSpace(stderr.String())
		if diagnostic != "" {
			return fmt.Errorf("external VCS adapter %s: %w: %s", operation, err, diagnostic)
		}
		return fmt.Errorf("external VCS adapter %s: %w", operation, err)
	}
	var response externalResponse
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		return fmt.Errorf("decode external VCS adapter %s response: %w", operation, err)
	}
	if response.ProtocolVersion != ExternalProtocolVersion {
		return fmt.Errorf("external VCS adapter %s response uses unsupported protocol version %d", operation, response.ProtocolVersion)
	}
	if response.Error != nil {
		return fmt.Errorf("external VCS adapter %s failed (%s): %s", operation, response.Error.Code, response.Error.Message)
	}
	if len(response.Result) == 0 {
		return fmt.Errorf("external VCS adapter %s response has no result", operation)
	}
	if err := json.Unmarshal(response.Result, result); err != nil {
		return fmt.Errorf("decode external VCS adapter %s result: %w", operation, err)
	}
	return nil
}

func validExternalStatus(status FileStatus) bool {
	switch status {
	case FileAdded, FileModified, FileDeleted, FileRenamed, FileUntracked:
		return true
	default:
		return false
	}
}
