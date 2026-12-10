// Package web embarque les pages de l'interface.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var embedded embed.FS

// FS retourne les pages à servir à la racine du site.
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
