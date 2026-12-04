package gitserver

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseRevAccepts(t *testing.T) {
	cases := map[string]Rev{
		"main":            {Base: "main"},
		"HEAD":            {Base: "HEAD"},
		"user/feature":    {Base: "user/feature"},
		"gh-pr/7":         {Base: "gh-pr/7"},
		"v1.2.0":          {Base: "v1.2.0"},
		"refs/heads/main": {Base: "refs/heads/main"},
		"refs/tags/v1":    {Base: "refs/tags/v1"},
		"feature+x@home":  {Base: "feature+x@home"},
		"--output=x":      {Base: "--output=x"},
		"abc":             {Base: "abc"},
		"3fff9bf":         {Base: "3fff9bf"},
		"3fff9bf4fbb0fc1078a31a811b7e7c6c6fb6d5e2": {Base: "3fff9bf4fbb0fc1078a31a811b7e7c6c6fb6d5e2"},
		"main~2":     {Base: "main", Steps: []RevStep{{'~', 2}}},
		"main~":      {Base: "main", Steps: []RevStep{{'~', 1}}},
		"main^":      {Base: "main", Steps: []RevStep{{'^', 1}}},
		"main^2~3^0": {Base: "main", Steps: []RevStep{{'^', 2}, {'~', 3}, {'^', 0}}},
		"HEAD~1000":  {Base: "HEAD", Steps: []RevStep{{'~', 1000}}},
		"3fff9bf^^":  {Base: "3fff9bf", Steps: []RevStep{{'^', 1}, {'^', 1}}},
	}
	for rev, want := range cases {
		got, ok := ParseRev(rev)
		if !ok {
			t.Errorf("ParseRev(%q) refused, want %+v", rev, want)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ParseRev(%q) = %+v, want %+v", rev, got, want)
		}
	}
}

func TestParseRevRefuses(t *testing.T) {
	for _, rev := range []string{
		"",
		"main^{/nomatch}",
		"main^{commit}",
		"main^{tree}",
		"main^{}",
		":/fix",
		"main:README.md",
		"main@{1}",
		"@{-1}",
		"@",
		"main..feature",
		"main...feature",
		"main~1001",
		"main~500~501",
		"main" + strings.Repeat("^", MaxRevDepth+1),
		"main~-1",
		"main~1x",
		"main^!",
		"main^@",
		"ma in",
		"main\n",
		"main\x00",
		"refs/heads/",
		"/main",
		"a//b",
		".hidden",
		"x.lock",
		"main.",
		"ma*",
		"ma?",
		"ma[1]",
		`ma\in`,
		"~1",
		"^1",
		strings.Repeat("a", MaxRevBytes+1),
	} {
		if got, ok := ParseRev(rev); ok {
			t.Errorf("ParseRev(%q) = %+v, want refused", rev, got)
		}
	}
}

func TestParseRevDepthBound(t *testing.T) {
	if !ValidRev("main~500~500") {
		t.Error("main~500~500 (1000 parents) refused")
	}
	if !ValidRev("main~1000^0") {
		t.Error("main~1000^0 refused: ^0 walks no parent")
	}
	if ValidRev("main~1000^") {
		t.Error("main~1000^ (1001 parents) accepted")
	}
}

func TestIsHexID(t *testing.T) {
	for s, want := range map[string]bool{
		"abc":                   false,
		"abcd":                  true,
		"ABCD12":                true,
		"abcg":                  false,
		"3fff9bf":               true,
		strings.Repeat("a", 40): true,
		strings.Repeat("a", 64): true,
		strings.Repeat("a", 65): false,
	} {
		if got := IsHexID(s); got != want {
			t.Errorf("IsHexID(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestErrInvalidRevIsUnknownRev(t *testing.T) {
	if !errors.Is(ErrInvalidRev, ErrUnknownRev) {
		t.Error("ErrInvalidRev is not an ErrUnknownRev")
	}
	if errors.Is(ErrUnknownRev, ErrInvalidRev) {
		t.Error("ErrUnknownRev is an ErrInvalidRev")
	}
}

func TestValidRefNameHasNoLengthCap(t *testing.T) {
	long := "refs/gitstack/lanes/01HPABCDEFGHJKMNPQRSTVWXYZ/" + strings.Repeat("b", 240) + "/manifest"
	if !ValidRefName(long) {
		t.Errorf("a %d-byte lane manifest ref was refused", len(long))
	}
	if !ValidRev(long) {
		t.Errorf("a %d-byte full ref with no steps was refused", len(long))
	}
	if short := strings.Repeat("b", 300); ValidRev(short) {
		t.Errorf("a %d-byte short name was accepted", len(short))
	}
	if ValidRev(long + "~1") {
		t.Errorf("a %d-byte full ref with a step was accepted", len(long)+2)
	}
}
