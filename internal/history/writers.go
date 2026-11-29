package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/SvatahLabs/git-local/internal/configtx"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/selection"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// LastWriters maps each path that keep accepts to the writer of the newest
// snapshot that changed it, among this workspace's newest limit snapshots
// (GL-157). A path changed only by unattributed snapshots maps to "". It
// reads the snapshots through three Git processes, not several per snapshot,
// so a briefing stays fast. It also returns the workspace it read, so the
// caller needn't discover it again.
func LastWriters(ctx context.Context, r *gitexec.Runner, cwd string, limit int, keep func(string) bool) (map[string]string, workspace.Context, error) {
	var found workspace.Context
	if limit < 1 || limit > 1000 {
		return nil, found, errors.New("writer scan limit must be between 1 and 1000")
	}
	writers := map[string]string{}
	err := configtx.ReadSelection(ctx, r, cwd, func(w workspace.Context, _ selection.State, _ []string, _ func() error) error {
		found = w
		first, err := head(ctx, r, w.Store, Ref(w.WorkspaceID))
		if err != nil || first == "" {
			return err
		}
		out, err := r.HistoryListing(ctx, w.Store, nil, "rev-list", "--max-count="+strconv.Itoa(limit), first)
		if err != nil {
			return err
		}
		ids := strings.Fields(string(out))
		var query strings.Builder
		for _, id := range ids {
			if !validOID(id) {
				return errors.New("invalid snapshot ID")
			}
			fmt.Fprintf(&query, "%s:metadata.json\n%s:%s\n", id, id, changedPathsBlob)
		}
		listing, err := r.HistoryListing(ctx, w.Store, strings.NewReader(query.String()), "cat-file", "--batch-check")
		if err != nil {
			return err
		}
		objects := strings.Split(strings.TrimSuffix(string(listing), "\n"), "\n")
		if len(objects) != 2*len(ids) {
			return errors.New("unexpected snapshot object listing")
		}
		blobs, err := r.HistoryBlobs(ctx, w.Store)
		if err != nil {
			return err
		}
		defer blobs.Close()
		read := func(object string, limit int64, required bool) ([]byte, error) {
			fields := strings.Fields(object)
			if len(fields) == 2 && fields[1] == "missing" && !required {
				return nil, nil
			}
			if len(fields) != 3 || fields[1] != "blob" {
				return nil, errors.New("invalid snapshot wrapper entry")
			}
			size, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil || size < 0 || size > limit {
				return nil, errors.New("snapshot metadata exceeds size limit")
			}
			var data bytes.Buffer
			err = blobs.Blob(fields[0], &data)
			return data.Bytes(), err
		}
		for i := range ids {
			data, err := read(objects[2*i], maxInlineMetadata, true)
			if err != nil {
				return err
			}
			var m struct {
				WorkspaceID  string   `json:"workspaceId"`
				Writer       string   `json:"writer"`
				ChangedPaths []string `json:"changedPaths"`
			}
			if err := json.Unmarshal(data, &m); err != nil || m.WorkspaceID != w.WorkspaceID {
				return errors.New("invalid snapshot metadata")
			}
			list, err := read(objects[2*i+1], int64(maxListBlob), false)
			if err != nil {
				return err
			}
			if len(list) > 0 {
				m.ChangedPaths = strings.Split(strings.TrimSuffix(string(list), "\x00"), "\x00")
			}
			for _, path := range m.ChangedPaths {
				if _, seen := writers[path]; !seen && keep(path) {
					writers[path] = m.Writer
				}
			}
		}
		return nil
	})
	return writers, found, err
}
