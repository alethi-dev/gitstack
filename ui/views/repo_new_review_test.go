package views

import (
	"strings"
	"testing"
)

func TestNewReviewBasesSkipStackBranches(t *testing.T) {
	data := RepoHomeData{Branches: []RepoHomeBranch{
		{Name: "main"},
		{Name: "feature", OpenReviewCount: 2},
		{Name: "release/1.x"},
	}}
	var got []string
	for _, b := range newReviewBases(data) {
		got = append(got, b.Name)
	}
	if strings.Join(got, ",") != "main,release/1.x" {
		t.Errorf("into options = %v, want main and release/1.x (no stack branch)", got)
	}
}
