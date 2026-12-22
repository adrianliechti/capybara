//go:build ignore

package main

import _ "embed"

//go:embed debian.erofs.zst
var debianImage string

func init() { debianRoot = debianImage }
