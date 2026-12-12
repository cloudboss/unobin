package main

import (
	"fmt"

	"github.com/cloudboss/unobin/pkg/ptr"
)

func main() { fmt.Println(ptr.Value[int](nil)) }
