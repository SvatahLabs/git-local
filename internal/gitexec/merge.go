package gitexec

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
)

// MergeLimit caps each input and the result of MergeFile.
const MergeLimit = 16 << 20

// ErrMergeTooLarge is MergeFile's error for a result over MergeLimit.
var ErrMergeTooLarge = errors.New("merge result exceeds limit")

type limitedBuffer struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > MergeLimit {
		b.overflow = true
		return 0, ErrMergeTooLarge
	}
	return b.buf.Write(p)
}

// MergeFile runs git merge-file on three in-memory versions, in a private
// directory of the runner, with no repository and no user configuration. It
// returns the merged bytes and whether the merge was clean; with union, Git
// keeps both sides of every clash (--union). The labels name the sides in
// conflict markers.
func (r *Runner) MergeFile(ctx context.Context, ours, base, theirs []byte, union bool) ([]byte, bool, error) {
	for _, b := range [][]byte{ours, base, theirs} {
		if len(b) > MergeLimit {
			return nil, false, errors.New("merge input exceeds limit")
		}
	}
	if err := r.CheckCapabilities(ctx); err != nil {
		return nil, false, err
	}
	dir, err := os.MkdirTemp(r.private, "merge-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)
	names := []string{}
	for _, item := range []struct {
		name string
		data []byte
	}{{"ours", ours}, {"base", base}, {"theirs", theirs}} {
		p := filepath.Join(dir, item.name)
		if err = os.WriteFile(p, item.data, 0600); err != nil {
			return nil, false, err
		}
		names = append(names, p)
	}
	args := []string{"merge-file", "-p"}
	if union {
		args = append(args, "--union")
	}
	args = append(args, "-L", "worktree", "-L", "base", "-L", "main", "--")
	args = append(args, names...)
	var out limitedBuffer
	_, err = r.runOutput(ctx, dir, true, nil, nil, nil, &out, args...)
	if out.overflow {
		return nil, false, ErrMergeTooLarge
	}
	var gitErr *Error
	if errors.As(err, &gitErr) && gitErr.Code > 0 && gitErr.Code < 128 {
		// merge-file exits with the number of conflicts.
		return out.buf.Bytes(), false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return out.buf.Bytes(), true, nil
}
