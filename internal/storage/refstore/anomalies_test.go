package refstore

import (
	"context"
	"testing"
)

func TestAnomalies(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	old := oid()
	if err := s.RecordAnomaly(ctx, Anomaly{RepoID: repo, Name: "refs/heads/x", Old: old, Kind: AnomalyDeleteNotApplied, Detail: "test"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Anomalies(ctx, repo)
	if err != nil || len(got) != 1 || got[0].Old != old || got[0].Kind != AnomalyDeleteNotApplied {
		t.Fatalf("anomalies %+v %v", got, err)
	}
	id := got[0].ID
	if err := s.ResolveAnomaly(ctx, repo, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Anomalies(ctx, repo); len(got) != 0 {
		t.Fatalf("resolved anomaly still listed: %+v", got)
	}
	if err := s.ResolveAnomaly(ctx, repo, id); err == nil {
		t.Fatal("resolving twice succeeded")
	}
}
