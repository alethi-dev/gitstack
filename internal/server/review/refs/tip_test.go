package refs

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func writeOpBundle(t *testing.T, bare, parent string, opIDs []string) string {
	t.Helper()
	var entries []TreeEntry
	for i, id := range opIDs {
		body := fmt.Sprintf(`{"op":"comment_created","op_id":%q}`, id)
		sha, err := HashObject(context.Background(), bare, []byte(body+"\n"))
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, TreeEntry{
			Name: fmt.Sprintf("op-%03d.json", i+1),
			Mode: "100644",
			SHA:  sha,
		})
	}
	tree, err := MakeTree(context.Background(), bare, entries)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := CommitTree(context.Background(), bare, CommitTreeArgs{
		Tree:       tree,
		Parent:     parent,
		AuthorName: "u", AuthorEmail: "u@x", AuthorWhen: "2026-05-09T12:00:00Z",
		CommitterName: "s", CommitterEmail: "s@x", CommitterWhen: "2026-05-09T12:00:00Z",
		Message: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestReadTipMissingRef(t *testing.T) {
	bare := initBareForTest(t)
	tip, err := ReadTip(context.Background(), bare,
		"refs/reviews/Iaaaa1111aaaa1111aaaa1111aaaa1111aaaa1111/users/"+testULID)
	if !errors.Is(err, ErrNoSuchRef) {
		t.Fatalf("err = %v; want ErrNoSuchRef", err)
	}
	if tip != "" {
		t.Errorf("tip = %q; want empty", tip)
	}
}

func TestReadTipExistingRef(t *testing.T) {
	bare := initBareForTest(t)
	refName := "refs/reviews/Iaaaa1111aaaa1111aaaa1111aaaa1111aaaa1111/users/" + testULID
	sha := writeOpBundle(t, bare, "", []string{"01HV0000000000000000000001"})
	if err := UpdateRef(context.Background(), bare, refName, sha, ""); err != nil {
		t.Fatal(err)
	}
	tip, err := ReadTip(context.Background(), bare, refName)
	if err != nil {
		t.Fatal(err)
	}
	if tip != sha {
		t.Errorf("tip = %q; want %q", tip, sha)
	}
}
