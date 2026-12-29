// supergrafo descarga supergrafo.json de una versión publicada de `contratos`, lo
// compara con el SHA-256 de esa versión y lo fija en supergrafo.lock (13 design §2).
//
//	go run ./cmd/supergrafo v0.1.0
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/sygns13/sisventas-v2-graphql-router/internal/descarga"
)

const releases = "https://github.com/sygns13/sisventas-v2-contratos/releases/download/"

var reVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

func main() {
	if err := correr(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "supergrafo:", err)
		os.Exit(1)
	}
}

func correr(args []string) error {
	if len(args) != 1 || !reVersion.MatchString(args[0]) {
		return errors.New("uso: supergrafo vX.Y.Z (desde la raíz del repo)")
	}
	version := args[0]
	grafo, err := bajar(version, "supergrafo.json")
	if err != nil {
		return err
	}
	publicado, err := bajar(version, "supergrafo.json.sha256")
	if err != nil {
		return err
	}
	suma := sha256.Sum256(grafo)
	sha := hex.EncodeToString(suma[:])
	if esperado, _, _ := strings.Cut(string(publicado), " "); esperado != sha {
		return fmt.Errorf("SHA-256 %s, la versión %s publica %s", sha, version, esperado)
	}
	if err := os.WriteFile("grafo/supergrafo.json", grafo, 0o644); err != nil { //nolint:gosec // G306: público
		return err
	}
	lock := fmt.Sprintf("version=%s\nsha256=%s\n", version, sha)
	if err := os.WriteFile("supergrafo.lock", []byte(lock), 0o644); err != nil { //nolint:gosec // G306: público
		return err
	}
	fmt.Printf("grafo/supergrafo.json = contratos %s (%s)\n", version, sha)
	return nil
}

func bajar(version, archivo string) ([]byte, error) {
	return descarga.Archivo(releases + version + "/" + archivo)
}
