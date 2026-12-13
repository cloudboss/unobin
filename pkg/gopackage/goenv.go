package gopackage

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

type goEnv struct {
	file map[string]string
}

func loadGoEnv() goEnv {
	values := map[string]string{}
	if path := goEnvFilePath(); path != "" {
		readGoEnvFile(path, values)
	}
	return goEnv{file: values}
}

func goEnvFilePath() string {
	if file := os.Getenv("GOENV"); file != "" {
		if file == "off" {
			return ""
		}
		return file
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "go", "env")
}

func readGoEnvFile(path string, dst map[string]string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line, data = data[:i], data[i+1:]
		} else {
			data = nil
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		eq := bytes.IndexByte(line, '=')
		if eq <= 0 || line[0] < 'A' || line[0] > 'Z' {
			continue
		}
		dst[string(line[:eq])] = string(line[eq+1:])
	}
}

func (e goEnv) get(name string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return e.file[name]
}

func (e goEnv) or(name, fallback string) string {
	if value := e.get(name); value != "" {
		return value
	}
	return fallback
}

func defaultCgoEnabled(goos, goarch string, env goEnv) bool {
	if goos != runtime.GOOS || goarch != runtime.GOARCH {
		return false
	}
	if !cgoSupported(goos, goarch) {
		return false
	}
	if env.get("CC") != "" {
		return true
	}
	cc := "gcc"
	switch goos {
	case "darwin", "ios", "freebsd", "openbsd":
		cc = "clang"
	}
	_, err := exec.LookPath(cc)
	return err == nil
}

func cgoSupported(goos, goarch string) bool {
	switch goos {
	case "js", "plan9", "wasip1":
		return false
	}
	return goarch != "wasm"
}
