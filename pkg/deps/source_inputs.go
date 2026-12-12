package deps

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/cloudboss/unobin/pkg/libraryapi"
)

type SourceInputs struct {
	Project  *Project
	Lock     *ProjectLock
	Versions map[string]string
}

func ReadSourceInputs(
	fsys fs.FS, replaceUnobin bool, replaceGoModules map[string]string,
) (*SourceInputs, error) {
	project, err := ReadProject(fsys)
	if errors.Is(err, fs.ErrNotExist) {
		project = &Project{}
	} else if err != nil {
		return nil, err
	}
	if err := CheckReplacementSentinels(project); err != nil {
		return nil, err
	}
	lock, err := ReadProjectLock(fsys)
	if errors.Is(err, fs.ErrNotExist) {
		lock = nil
	} else if err != nil {
		return nil, err
	}
	versions := map[string]string{}
	if replaceUnobin {
		versions[libraryapi.UnobinModulePath] = ReplacementSentinel
	}
	for dep := range project.Replace {
		versions[dep.String()] = ReplacementSentinel
	}
	for module := range replaceGoModules {
		versions[module] = ReplacementSentinel
	}
	inputs := &SourceInputs{Project: project, Lock: lock, Versions: versions}
	if lock == nil {
		return inputs, nil
	}
	for _, id := range lock.SortedIDs() {
		dep, err := ParseDependency(id)
		if err != nil {
			return nil, err
		}
		_, replaced := ReplacementFor(project.Replace, dep)
		full := dep.URL
		if dep.Subdir != "" {
			full += "/" + dep.Subdir
		}
		for module := range replaceGoModules {
			if full == module || strings.HasPrefix(full, module+"/") {
				replaced = true
				break
			}
		}
		if replaced || versions[id] == ReplacementSentinel {
			versions[id] = ReplacementSentinel
			continue
		}
		version := lock.Deps[id].Version
		minimum := project.Requires[dep].Version
		if minimum != "" && semver.Compare(version, minimum) < 0 {
			return nil, fmt.Errorf(
				"project-lock.ub selects %s@%s below the project.ub minimum %s. "+
					"Run `unobin deps sync`", id, version, minimum)
		}
		versions[id] = version
	}
	return inputs, nil
}
