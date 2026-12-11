package deps

import (
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/mod/module"
)

const ReplacementSentinel = "v0.0.0-unobin-replaced"

func IsReplacementSentinel(v string) bool {
	return v == ReplacementSentinel
}

func CheckNoReplacementSentinelInProjectLock(projectLock *ProjectLock) error {
	if projectLock == nil {
		return nil
	}
	for id, dep := range projectLock.Deps {
		if dep != nil && IsReplacementSentinel(dep.Version) {
			return fmt.Errorf(
				"project-lock: dependency %q: %s is reserved for project replacements",
				id, ReplacementSentinel)
		}
	}
	return nil
}

func CheckReplacementSentinels(project *Project) error {
	if project == nil {
		return nil
	}
	for dep, req := range project.Requires {
		if !IsReplacementSentinel(req.Version) {
			continue
		}
		if _, ok := project.Replace[dep]; ok {
			continue
		}
		return fmt.Errorf(
			"project: dependency %s: %s is reserved for project replacements; "+
				"add an exact project.replace entry",
			dep, ReplacementSentinel)
	}
	return nil
}

func GoReplacementSentinel(modulePath string) (string, error) {
	major, ok, err := moduleMajor(modulePath)
	if err != nil {
		return "", err
	}
	if !ok || major < 2 {
		return ReplacementSentinel, nil
	}
	return fmt.Sprintf("v%d.0.0-unobin-replaced", major), nil
}

func moduleMajor(modulePath string) (int, bool, error) {
	_, pathMajor, ok := module.SplitPathVersion(modulePath)
	if !ok || pathMajor == "" {
		return 0, false, nil
	}
	suffix := strings.TrimLeft(pathMajor, "/.")
	suffix = strings.TrimPrefix(suffix, "v")
	suffix, _, _ = strings.Cut(suffix, "-")
	major, err := strconv.Atoi(suffix)
	if err != nil {
		return 0, false, fmt.Errorf("module path %q: invalid major suffix %q", modulePath, pathMajor)
	}
	return major, true, nil
}
