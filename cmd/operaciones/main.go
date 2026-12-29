// operaciones baja el manifiesto de operaciones persistidas de un commit de `frontend`, comprueba cada SHA-256 y deja
// en ops/operaciones los archivos que lee Cosmo, fijados en operaciones.lock (13 design §4).
//
// Conserva también las del manifiesto anterior: el SPA desplegado las sigue usando hasta que se despliega el nuevo.
//
//	go run ./cmd/operaciones <commit> [<commit del SPA desplegado>]
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"

	"github.com/sygns13/sisventas-v2-graphql-router/internal/descarga"
)

const (
	origen  = "https://raw.githubusercontent.com/sygns13/sisventas-v2-frontend/"
	carpeta = "ops/operaciones"
	archivo = "operaciones.lock"
)

var (
	// Una rama o un tag pueden cambiar de contenido.
	reCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	reNombre = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*_[A-Z][A-Za-z0-9]*$`)
	// El manifiesto sale de `print` de graphql-js: cada definición empieza en la columna 0.
	reOperacion = regexp.MustCompile(`(?m)^(query|mutation|subscription)\b ?(\w*)`)
)

// manifiesto es el de `frontend`: { sha256: documento }.
type manifiesto map[string]string

type version struct {
	Commit      string            `json:"commit"`
	Operaciones map[string]string `json:"operaciones"` // nombre: sha256
}

type candado struct {
	Actual   version  `json:"actual"`
	Anterior *version `json:"anterior,omitempty"`
}

func main() {
	if err := correr(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "operaciones:", err)
		os.Exit(1)
	}
}

func correr(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("uso: operaciones <commit> [<commit del SPA desplegado>] (desde la raíz del repo)")
	}
	previo, err := leerCandado(archivo)
	if err != nil {
		return err
	}
	documentos := manifiesto{}
	bajar := func(commit string) (version, error) {
		if !reCommit.MatchString(commit) {
			return version{}, fmt.Errorf("%q: se espera un commit completo (40 hexadecimales)", commit)
		}
		b, err := descarga.Archivo(origen + commit + "/operaciones/operaciones.json")
		if err != nil {
			return version{}, err
		}
		m, v, err := leerManifiesto(b, commit)
		if err != nil {
			return version{}, fmt.Errorf("manifiesto de %s: %w", commit, err)
		}
		maps.Copy(documentos, m)
		return v, nil
	}

	var nuevo candado
	if nuevo.Actual, err = bajar(args[0]); err != nil {
		return err
	}
	anterior := commitAnterior(previo, nuevo.Actual)
	if len(args) == 2 {
		anterior = args[1]
	}
	if anterior != "" {
		v, err := bajar(anterior)
		if err != nil {
			return err
		}
		nuevo.Anterior = &v
	}
	if err := escribir(carpeta, documentos); err != nil {
		return err
	}
	b, err := json.MarshalIndent(nuevo, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(archivo, append(b, '\n'), 0o644); err != nil { //nolint:gosec // G306: público
		return err
	}
	fmt.Printf("%s: %d operaciones (actual %s", carpeta, len(documentos), args[0])
	if anterior != "" {
		fmt.Printf(", anterior %s", anterior)
	}
	fmt.Println(")")
	return nil
}

func leerCandado(ruta string) (*candado, error) {
	b, err := os.ReadFile(ruta) //nolint:gosec // G304: constante
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c candado
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", ruta, err)
	}
	return &c, nil
}

// commitAnterior: el actual pasa a anterior solo si el nuevo trae otras operaciones; si no, se perderían sin motivo las
// que aún usa el SPA desplegado.
func commitAnterior(previo *candado, nuevo version) string {
	switch {
	case previo == nil:
		return ""
	case !maps.Equal(previo.Actual.Operaciones, nuevo.Operaciones):
		return previo.Actual.Commit
	case previo.Anterior != nil:
		return previo.Anterior.Commit
	}
	return ""
}

// leerManifiesto comprueba lo que el router no comprobaría: Cosmo sirve lo que diga el archivo, sea o no el del hash.
func leerManifiesto(b []byte, commit string) (manifiesto, version, error) {
	v := version{Commit: commit, Operaciones: map[string]string{}}
	var m manifiesto
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, v, err
	}
	if len(m) == 0 {
		return nil, v, errors.New("sin operaciones")
	}
	for hash, doc := range m {
		if suma := sha256.Sum256([]byte(doc)); hex.EncodeToString(suma[:]) != hash {
			return nil, v, fmt.Errorf("%q no es el SHA-256 de su documento", hash)
		}
		ops := reOperacion.FindAllStringSubmatch(doc, -1)
		if len(ops) != 1 {
			return nil, v, fmt.Errorf("%s: %d operaciones en el documento, se espera una", hash, len(ops))
		}
		tipo, nombre := ops[0][1], ops[0][2]
		if tipo == "mutation" {
			return nil, v, fmt.Errorf("%s: los comandos van por REST (ADR-003)", nombre)
		}
		if !reNombre.MatchString(nombre) {
			return nil, v, fmt.Errorf("operación %q: se espera Pantalla_Accion (GQL-R4)", nombre)
		}
		if _, repetida := v.Operaciones[nombre]; repetida {
			return nil, v, fmt.Errorf("%s: operación repetida", nombre)
		}
		v.Operaciones[nombre] = hash
	}
	return m, v, nil
}

// escribir deja en dir exactamente las operaciones de m, en el formato de Cosmo.
func escribir(dir string, m manifiesto) error {
	viejos, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}
	for hash, doc := range m {
		b, err := json.Marshal(struct {
			Version int    `json:"version"`
			Body    string `json:"body"`
		}{1, doc})
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, hash+".json"), append(b, '\n'), 0o644); err != nil { //nolint:gosec // G306: público
			return err
		}
	}
	for _, ruta := range viejos {
		hash := filepath.Base(ruta[:len(ruta)-len(".json")])
		if _, sigue := m[hash]; !sigue {
			if err := os.Remove(ruta); err != nil {
				return err
			}
		}
	}
	return nil
}
