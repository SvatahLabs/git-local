// Package textmerge merges three versions of a text file line by line.
package textmerge

import (
	"bytes"
	"context"
	"errors"

	"github.com/SvatahLabs/git-local/internal/gitexec"
)

// Lines splits data into lines, each keeping its line ending.
func Lines(data []byte) [][]byte {
	out := [][]byte{}
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			out = append(out, data)
			break
		}
		out = append(out, data[:i+1])
		data = data[i+1:]
	}
	return out
}

// PureInserts reports whether side only adds lines to base: every line of
// base appears in side, in order, so no line was removed or changed.
func PureInserts(base, side []byte) bool {
	b, s := Lines(base), Lines(side)
	i := 0
	for _, line := range s {
		if i < len(b) && bytes.Equal(line, b[i]) {
			i++
		}
	}
	return i == len(b)
}

// Merge3 merges ours and theirs against base with git merge-file. When the
// plain merge clashes and both sides only inserted lines into a base that has
// some, it keeps both insertions (--union) and reports a clean merge. A result
// over gitexec.MergeLimit is not clean.
func Merge3(ctx context.Context, r *gitexec.Runner, ours, base, theirs []byte) ([]byte, bool, error) {
	merged, clean, err := r.MergeFile(ctx, ours, base, theirs, false)
	if errors.Is(err, gitexec.ErrMergeTooLarge) {
		return nil, false, nil
	}
	if err != nil || clean {
		return merged, clean, err
	}
	if len(base) > 0 && PureInserts(base, ours) && PureInserts(base, theirs) {
		merged, _, err = r.MergeFile(ctx, ours, base, theirs, true)
		if errors.Is(err, gitexec.ErrMergeTooLarge) {
			return nil, false, nil
		}
		return merged, err == nil, err
	}
	return merged, false, nil
}
