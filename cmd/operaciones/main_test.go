package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func huella(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func con(docs ...string) []byte {
	m := manifiesto{}
	for _, d := range docs {
		m[huella(d)] = d
	}
	b, _ := json.Marshal(m)
	return b
}

func TestLeerManifiesto(t *testing.T) {
	const consulta = "query A_B {\n  a {\n    ...F\n  }\n}\n\nfragment F on T {\n  mutation\n  query\n}"
	m, v, err := leerManifiesto(con(consulta, "subscription A_C {\n  a\n}"), "c1")
	if err != nil || len(m) != 2 || v.Commit != "c1" || v.Operaciones["A_B"] != huella(consulta) {
		t.Fatalf("%v %+v", err, v)
	}
	for nombre, c := range map[string]struct {
		json []byte
		err  string
	}{
		"vacío":               {[]byte(`{}`), "sin operaciones"},
		"otro documento":      {[]byte(`{"` + huella("query A_B { a }") + `":"query A_B { b }"}`), "no es el SHA-256"},
		"hash con ruta":       {[]byte(`{"../../config":"query A_B { a }"}`), "no es el SHA-256"},
		"mutación":            {con("mutation A_B { a }"), "REST"},
		"sin nombre":          {con("query { a }"), "Pantalla_Accion"},
		"anónima":             {con("{ a }"), "0 operaciones"},
		"nombre sin pantalla": {con("query a { a }"), "Pantalla_Accion"},
		"dos en un documento": {con("query A_B { a }\nquery A_C { a }"), "2 operaciones"},
		"mismo nombre, dos":   {con("query A_B { a }", "query A_B { b }"), "repetida"},
		"no es un manifiesto": {[]byte(`[]`), "cannot unmarshal"},
		"consulta y mutación": {con("query A_B { a }\nmutation A_C { a }"), "2 operaciones"},
	} {
		if _, _, err := leerManifiesto(c.json, "c1"); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, se esperaba %q", nombre, err, c.err)
		}
	}
}

func TestCommitAnterior(t *testing.T) {
	ops := func(h string) map[string]string { return map[string]string{"A_B": h} }
	previo := &candado{Actual: version{"c2", ops("2")}, Anterior: &version{"c1", ops("1")}}
	for nombre, c := range map[string]struct {
		previo *candado
		nuevo  version
		quiere string
	}{
		"primera vez":                     {nil, version{"c1", ops("1")}, ""},
		"otras operaciones":               {previo, version{"c3", ops("3")}, "c2"},
		"otro commit, mismas operaciones": {previo, version{"c3", ops("2")}, "c1"},
		"repetir":                         {previo, version{"c2", ops("2")}, "c1"},
		"repetir sin anterior":            {&candado{Actual: version{"c1", ops("1")}}, version{"c1", ops("1")}, ""},
	} {
		if r := commitAnterior(c.previo, c.nuevo); r != c.quiere {
			t.Errorf("%s: %q, se esperaba %q", nombre, r, c.quiere)
		}
	}
}

func TestEscribir(t *testing.T) {
	dir := t.TempDir()
	const doc = "query A_B {\n  a(b: \"<>&\")\n}"
	for _, a := range []string{"README.md", huella("vieja") + ".json"} {
		if err := os.WriteFile(filepath.Join(dir, a), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := escribir(dir, manifiesto{huella(doc): doc}); err != nil {
		t.Fatal(err)
	}
	hay, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(hay) != 2 {
		t.Fatalf("quedó %v", hay)
	}
	b, err := os.ReadFile(filepath.Join(dir, huella(doc)+".json")) //nolint:gosec // G304: carpeta de la prueba
	var op struct {
		Version int
		Body    string
	}
	if err != nil || json.Unmarshal(b, &op) != nil || op.Version != 1 || op.Body != doc {
		t.Fatalf("%v %s", err, b)
	}
}
