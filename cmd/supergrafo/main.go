// supergrafo descarga supergrafo.json de una versión publicada de `contratos`, lo
// compara con el SHA-256 de esa versión y lo fija en supergrafo.lock (13 design §2).
//
//	go run ./cmd/supergrafo v0.1.0
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releases+version+"/"+archivo, nil) //nolint:gosec // G704: URL fija; version pasó reVersion
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req) //nolint:gosec // G704
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s: estado %d", version, archivo, res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 32<<20))
}
