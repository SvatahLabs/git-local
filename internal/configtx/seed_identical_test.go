package configtx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// GL-154 fix pass 3 L2: a seed whose file list moves beside its journal
// keeps its identical files there too; an interrupted seed resumes with
// them, sync reads them, and validation refuses a damaged list.
func TestSeedIdenticalListBesideTheJournalResumesAndValidates(t *testing.T) {
	t.Parallel()
	repo, r, main := fixture(t)
	repo.Commit()
	ctx := context.Background()
	put(t, repo.Root, "notes/x.md", "x\n")
	if _, err := Change(ctx, r, repo.Root, true, "notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRole(ctx, r, repo.Root, "notes", roles.Mirrored); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	repo.Git("worktree", "add", "-q", "-b", "seed", linked)
	w, err := workspace.Init(ctx, r, linked)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := r.History(ctx, w.Store, strings.NewReader("seeded"), "hash-object", "-w", "--stdin", "--no-filters")
	if err != nil {
		t.Fatal(err)
	}
	planner, paths := largeSeedPlanner(main, strings.TrimSpace(string(blob)), 650)
	identical := append([]string{}, paths[:3]...)
	for _, p := range identical {
		put(t, linked, p, "seeded")
	}
	stop := fmt.Sprintf("seed-file-%d", len(paths)/2)
	result, err := seed(ctx, r, linked, planner, func(name string) error {
		if name == stop {
			return errors.New("injected interruption")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "injected interruption") || result.TransactionID == "" {
		t.Fatalf("seed did not stop at %s: %+v %v", stop, result, err)
	}
	if !reflect.DeepEqual(result.Identical, identical) {
		t.Fatal(result.Identical)
	}
	journal, err := os.ReadFile(filepath.Join(w.Common, "gitlocal", seedPath(result.TransactionID)))
	if err != nil || strings.Contains(string(journal), identical[0]) || strings.Contains(string(journal), "identical") {
		t.Fatalf("seed journal holds the identical list: %v", err)
	}
	list, err := os.ReadFile(filepath.Join(w.Common, "gitlocal", seedFilesPath(result.TransactionID)))
	if err != nil || !strings.Contains(string(list), identical[0]) {
		t.Fatalf("file list beside the journal lacks the identical list: %v", err)
	}
	if _, err = RecoverSeed(ctx, r, linked, result.TransactionID, false); err != nil {
		t.Fatal(err)
	}
	info, err := ReadSyncInfo(ctx, r, linked)
	if err != nil || info.SeedUnreadable != "" {
		t.Fatal(info.SeedUnreadable, err)
	}
	got := []string{}
	for p := range info.SeedIdentical {
		got = append(got, p)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, identical) || len(info.SeedCreated) != len(paths)-len(identical) {
		t.Fatal(got, len(info.SeedCreated))
	}
	meta, err := storage.OpenDir(filepath.Join(w.Common, "gitlocal"))
	if err != nil {
		t.Fatal(err)
	}
	defer meta.Close()
	j, err := readSeed(meta, seedCompletedPath(result.TransactionID))
	if err != nil {
		t.Fatal(err)
	}
	if err = validateSeed(j, w.RepositoryID, w.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]string{
		"unsorted":   {identical[1], identical[0]},
		"duplicate":  {identical[0], identical[0]},
		"seeded":     {identical[0], paths[10]},
		"invalid":    {"notes/../x"},
		"unselected": {"other/x"},
	} {
		damaged := j
		damaged.Identical = bad
		if err = validateSeed(damaged, w.RepositoryID, w.WorkspaceID); err == nil {
			t.Fatal(name, "identical list accepted")
		}
	}
}

// GL-154 fix pass 3 L2: a journal that names a file list beside it holds no
// identical list of its own.
func TestDecodeSeedRefusesAnInlineIdenticalListBesideAFileList(t *testing.T) {
	data, err := json.Marshal(seedJournal{SchemaVersion: 1, Kind: "seed", ID: "6f1f7a52-3c39-4e0e-9a43-3e3b2f6a1c55", FilesDigest: strings.Repeat("a", 64), Identical: []string{"notes/a"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = decodeSeed(data, func(string) ([]byte, error) {
		t.Fatal("read the file list")
		return nil, nil
	}); err == nil {
		t.Fatal("inline identical list accepted")
	}
}
