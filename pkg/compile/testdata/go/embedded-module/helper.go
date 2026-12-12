package helper

import _ "embed"

//go:embed go.mod
var module string

func Value() string { return module }
