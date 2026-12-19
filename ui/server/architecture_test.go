package server_test

import (
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// TestArchitecture_ImportDirection enforces the rules locked in spec
// §Code layout:
//
//	components imports nothing in ui/
//	ogcard     imports nothing in ui/ (the share-card renderer, a leaf)
//	prefetch   imports nothing in ui/ (hover prefetch policy, a leaf)
//	views      may import components
//	server     may import views, components, ogcard, prefetch and theme
//	testutil   may import all of the above
//	widgets/*  must contain no Go packages (TS-only by rule)
func TestArchitecture_ImportDirection(t *testing.T) {
	t.Parallel()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedImports,
		Dir:  "../..",
	}
	pkgs, err := packages.Load(cfg, "github.com/alethi-dev/gitstack/ui/...")
	if err != nil {
		t.Fatalf("packages.Load: %v", err)
	}
	if len(pkgs) == 0 {
		t.Fatalf("no packages loaded under ui/")
	}

	const (
		modBase     = "github.com/alethi-dev/gitstack/ui"
		modWidgets  = "github.com/alethi-dev/gitstack/ui/widgets"
		modViews    = "github.com/alethi-dev/gitstack/ui/views"
		modComps    = "github.com/alethi-dev/gitstack/ui/components"
		modTheme    = "github.com/alethi-dev/gitstack/ui/theme"
		modServer   = "github.com/alethi-dev/gitstack/ui/server"
		modOGCard   = "github.com/alethi-dev/gitstack/ui/ogcard"
		modPrefetch = "github.com/alethi-dev/gitstack/ui/prefetch"
	)

	for _, p := range pkgs {
		if strings.HasPrefix(p.PkgPath, modWidgets) {
			t.Errorf("ui/widgets/ must contain no Go packages, found %q (widgets are TS-only)", p.PkgPath)
			continue
		}

		if p.PkgPath == modComps || p.PkgPath == modOGCard || p.PkgPath == modPrefetch {
			for imp := range p.Imports {
				if strings.HasPrefix(imp, modBase) && imp != modBase {
					t.Errorf("%s must not import other ui/ packages; imports %q", p.PkgPath, imp)
				}
			}
		}

		if p.PkgPath == modViews {
			for imp := range p.Imports {
				if !strings.HasPrefix(imp, modBase) || imp == modBase {
					continue
				}
				if imp != modComps && imp != modTheme {
					t.Errorf("ui/views imports %q; only ui/components and ui/theme allowed", imp)
				}
			}
		}

		if p.PkgPath == modServer {
			for imp := range p.Imports {
				if !strings.HasPrefix(imp, modBase) || imp == modBase {
					continue
				}
				if imp != modViews && imp != modComps && imp != modOGCard && imp != modPrefetch && imp != modTheme {
					t.Errorf("ui/server imports %q; only ui/views, ui/components, ui/ogcard, ui/prefetch or ui/theme allowed", imp)
				}
			}
		}
	}
}
