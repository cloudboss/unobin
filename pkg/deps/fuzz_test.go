package deps

import (
	"fmt"
	"testing"
	"testing/fstest"

	"golang.org/x/mod/semver"

	"github.com/cloudboss/unobin/internal/fuzzgen"
)

type fuzzFetcher struct {
	projects map[string]*Project
}

func (f fuzzFetcher) Fetch(dep Dependency, version string) (*Project, error) {
	return f.projects[dep.String()+"@"+version], nil
}

func FuzzResolveGraphMVS(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	f.Add([]byte{3, 0, 1, 2, 1, 2, 0, 2, 0, 1, 0, 1, 2})

	nodes := []Dependency{
		{URL: "example.com/a"},
		{URL: "example.com/b"},
		{URL: "example.com/c"},
		{URL: "example.com/d", Subdir: "sub"},
	}
	versions := []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.2.1-rc.1", "v2.0.0"}

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)
		root := &Project{Requires: map[Dependency]Requirement{}}
		for range cur.Count(4) {
			d := fuzzgen.Pick(cur, nodes)
			v := fuzzgen.Pick(cur, versions)
			root.SetRequire(d, v, false)
		}

		projects := map[string]*Project{}
		for _, dep := range nodes {
			for _, ver := range versions {
				p := &Project{Requires: map[Dependency]Requirement{}}
				for range cur.Count(3) {
					target := fuzzgen.Pick(cur, nodes)
					floor := fuzzgen.Pick(cur, versions)
					p.SetRequire(target, floor, false)
				}
				projects[dep.String()+"@"+ver] = p
			}
		}

		res1, err1 := ResolveWithTrace(root, fuzzFetcher{projects: projects})
		res2, err2 := ResolveWithTrace(root, fuzzFetcher{projects: projects})
		if err1 != nil || err2 != nil {
			t.Fatalf("ResolveWithTrace unexpected error: %v / %v", err1, err2)
		}
		if len(res1.Selection) != len(res2.Selection) {
			t.Fatalf("ResolveWithTrace nondeterministic count")
		}
		for dep, chosen := range res1.Selection {
			if res2.Selection[dep] != chosen {
				t.Fatalf("ResolveWithTrace nondeterministic for %s: %s vs %s",
					dep, chosen, res2.Selection[dep])
			}
			chain := res1.Chain(dep)
			if len(chain) == 0 {
				t.Fatalf("missing requirement chain for %s@%s", dep, chosen)
			}
			last := chain[len(chain)-1]
			if last.Requires != dep || last.MinimumVersion != chosen {
				t.Fatalf("invalid chain end for %s@%s: %+v", dep, chosen, last)
			}
		}

		for dep, req := range root.Requires {
			chosen, ok := res1.Selection[dep]
			if !ok || semver.Compare(chosen, req.Version) < 0 {
				t.Fatalf("root requirement %s@%s not satisfied by %q", dep, req.Version, chosen)
			}
		}
		for dep, chosen := range res1.Selection {
			p := projects[dep.String()+"@"+chosen]
			if p == nil {
				continue
			}
			for reqDep, req := range p.Requires {
				got, ok := res1.Selection[reqDep]
				if !ok || semver.Compare(got, req.Version) < 0 {
					t.Fatalf("transitive requirement %s@%s -> %s@%s not satisfied by %q",
						dep, chosen, reqDep, req.Version, got)
				}
			}
		}
	})
}

func FuzzProjectLockAndVersions(f *testing.F) {
	f.Add([]byte("project: {\n  requires: {\n    'example.com/lib': { version: 'v1.2.3' }\n  }\n}\n"), "v1.2")
	f.Add([]byte("project-lock: {\n  version: 1\n  toolchain: { unobin-version: 'v0.15.0' }\n  deps: {}\n}\n"), "latest")

	f.Fuzz(func(t *testing.T, src []byte, query string) {
		if len(src) > 8<<10 || len(query) > 64 {
			return
		}
		if proj, err := parseProject(src); err == nil {
			encoded := EncodeProject(proj)
			reparsed, err := parseProject(encoded)
			if err != nil {
				t.Fatalf("EncodeProject emitted unparseable project.ub: %v\n%s", err, encoded)
			}
			if reparsed.UnobinVersion != proj.UnobinVersion ||
				len(reparsed.Requires) != len(proj.Requires) {
				t.Fatalf("project encode-decode mismatch")
			}
		}
		if lock, err := DecodeProjectLock(src); err == nil {
			encoded, err := EncodeProjectLock(lock)
			if err != nil {
				t.Fatalf("EncodeProjectLock failed on decoded lock: %v", err)
			}
			reparsed, err := DecodeProjectLock(encoded)
			if err != nil {
				t.Fatalf("DecodeProjectLock failed on encoded lock: %v\n%s", err, encoded)
			}
			if reparsed.Version != lock.Version || len(reparsed.Deps) != len(lock.Deps) {
				t.Fatalf("project-lock encode-decode mismatch")
			}
		}

		dep := Dependency{URL: "example.com/repo", Subdir: "sub"}
		tags := []string{"sub/v1.0.0", "sub/v1.2.0", "sub/v1.2.3", "sub/v2.0.0-alpha.1", query}
		_, _ = ResolveVersion(dep, query, tags)
		_, _ = VersionCandidates(dep, query, tags)

		fsys := fstest.MapFS{
			"factory.ub": &fstest.MapFile{Data: src, Mode: 0o644},
		}
		h1, err1 := HashUBProject(fsys)
		h2, err2 := HashUBProject(fsys)
		if (err1 == nil) != (err2 == nil) || h1 != h2 {
			t.Fatalf("HashUBProject nondeterministic: (%q,%v) vs (%q,%v)", h1, err1, h2, err2)
		}
		if err1 == nil && !hasHashAlgorithm(h1) {
			t.Fatalf("HashUBProject returned hash without algorithm: %q", h1)
		}
	})
}

func FuzzParseDependency(f *testing.F) {
	f.Add("example.com/repo")
	f.Add("example.com/repo//sub/pkg")
	f.Add("example.com/repo//../escape")
	f.Add(fmt.Sprintf("example.com/%s", "a"))

	f.Fuzz(func(t *testing.T, id string) {
		if len(id) > 256 {
			return
		}
		dep, err := ParseDependency(id)
		if err != nil {
			return
		}
		reparsed, err := ParseDependency(dep.String())
		if err != nil || reparsed != dep {
			t.Fatalf("ParseDependency(%q) -> %q failed inverse: %v", id, dep.String(), err)
		}
	})
}
