//go:build ignore

package main

import _ "embed"

//go:embed debian.erofs.zst
var debian string

func init() { rootImage = debian }
