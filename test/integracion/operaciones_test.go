package integracion

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator/rules"
)

const carpetaOps = "../../ops"

type versionOps struct {
	Commit      string
	Operaciones map[string]string // nombre: sha256
}

// candado lee operaciones.lock.
func candado(t *testing.T) (actual versionOps, todas map[string]string) {
	t.Helper()
	b, err := os.ReadFile("../../operaciones.lock")
	if err != nil {
		t.Fatal(err)
	}
	var c struct{ Actual, Anterior versionOps }
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	todas = map[string]string{} // sha256: nombre
	for _, v := range []versionOps{c.Anterior, c.Actual} {
		for nombre, hash := range v.Operaciones {
			todas[hash] = nombre
		}
	}
	return c.Actual, todas
}

func documento(t *testing.T, hash string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(carpetaOps, "operaciones", hash+".json")) //nolint:gosec // G304: hash del lock
	if err != nil {
		t.Fatal(err)
	}
	var op struct {
		Version int
		Body    string
	}
	if err := json.Unmarshal(b, &op); err != nil || op.Version != 1 {
		t.Fatalf("%s: %v, versión %d", hash, err, op.Version)
	}
	return op.Body
}

// Lo que va en la imagen es lo de operaciones.lock, ni más ni menos.
func TestOperacionesFijadas(t *testing.T) {
	_, todas := candado(t)
	archivos, err := filepath.Glob(filepath.Join(carpetaOps, "operaciones", "*.json"))
	if err != nil || len(archivos) == 0 {
		t.Fatalf("sin operaciones: %v", err)
	}
	for _, a := range archivos {
		hash := strings.TrimSuffix(filepath.Base(a), ".json")
		if todas[hash] == "" {
			t.Errorf("%s no está en operaciones.lock: `task operaciones:actualizar REF=<commit>`", hash)
		}
	}
	for hash, nombre := range todas {
		if doc := documento(t, hash); sha(doc) != hash {
			t.Errorf("%s: el documento no es el de su SHA-256", nombre)
		}
	}
}

// Cada operación persistida, por su hash y en modo producción: válida contra el supergrafo, dentro de los límites
// (profundidad, alias, costo) y sin N+1, es decir, las mismas peticiones a subgrafos con 1 fila que con 20 (GQL-R2).
func TestOperaciones(t *testing.T) {
	_, todas := candado(t)
	sim := nuevoSimulado(t)
	overrides := "version: \"1\"\noverrides:\n  subgraphs:\n"
	for _, s := range []string{"organizacion", "catalogo", "clientes", "precios", "inventario"} {
		srv := httptest.NewServer(sim.de(s))
		defer srv.Close()
		overrides += fmt.Sprintf("    %s: { routing_url: %q }\n", s, srv.URL+"/graphql")
	}
	r := &router{nombre: "operaciones", vars: []map[string]string{entornoAbierto[0], {"SV_GQL_OPERACIONES": carpetaOps}}, extra: overrides}
	if err := r.arrancar(binario, carpeta); err != nil {
		t.Fatalf("%v\n%s", err, r.log.String())
	}
	defer r.parar()

	tok := token(t, nil)
	for hash, nombre := range todas {
		t.Run(nombre, func(t *testing.T) {
			doc := documento(t, hash)
			q, err := parser.ParseQuery(&ast.Source{Input: doc})
			if err != nil {
				t.Fatal(err)
			}
			if q.Operations[0].Operation == ast.Subscription {
				// Necesita NATS: la recorre TestE2E_Operaciones. Aquí, que sea válida.
				if _, errs := gqlparser.LoadQueryWithRules(sim.esquema, doc, rules.NewDefaultRules()); len(errs) > 0 {
					t.Error(errs)
				}
				return
			}
			cuerpo, _ := json.Marshal(map[string]any{
				"variables":  sim.variables(q.Operations[0]),
				"extensions": map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": hash}},
			})
			medir := func(filas int) string {
				sim.preparar(filas)
				res := r.enviar(t, tok, cuerpo, nil)
				if res.Estado != http.StatusOK || len(res.Errors) != 0 || res.Data == nil {
					t.Fatalf("%d filas: %d %s", filas, res.Estado, res.Cuerpo)
				}
				return sim.conteo()
			}
			una, veinte := medir(1), medir(20)
			t.Logf("peticiones: %s", una)
			if una != veinte {
				t.Errorf("con 1 fila, %s; con 20, %s", una, veinte)
			}

			// El texto con un cambio ya no es la operación.
			antes := sim.conteo()
			if res := r.consultar(t, tok, doc+" "); res.Estado != http.StatusForbidden || res.Data != nil || sim.conteo() != antes {
				t.Errorf("con un cambio: %d %s, se esperaba 403", res.Estado, res.Cuerpo)
			}
		})
	}
}

// simulado responde cualquier consulta con datos inventados según el esquema del supergrafo; cada lista trae `filas`.
type simulado struct {
	esquema *ast.Schema

	mu         sync.Mutex
	filas, id  int
	peticiones map[string]int
}

func nuevoSimulado(t *testing.T) *simulado {
	t.Helper()
	b, err := os.ReadFile("../../grafo/supergrafo.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		EngineConfig struct{ GraphqlSchema string }
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	s, err := gqlparser.LoadSchema(&ast.Source{Name: "supergrafo", Input: g.EngineConfig.GraphqlSchema})
	if err != nil {
		t.Fatal(err)
	}
	return &simulado{esquema: s}
}

func (s *simulado) preparar(filas int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.filas, s.peticiones = filas, map[string]int{}
}

// conteo: "catalogo 1, precios 2".
func (s *simulado) conteo() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.peticiones) // ordena las claves
	return strings.NewReplacer("{", "", "}", "", `"`, "", ":", " ", ",", ", ").Replace(string(b))
}

func (s *simulado) de(nombre string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p struct {
			Query     string
			Variables map[string]any
		}
		_ = json.Unmarshal(b, &p)
		q, err := parser.ParseQuery(&ast.Source{Input: p.Query})
		if err != nil || len(q.Operations) != 1 {
			http.Error(w, "consulta no prevista: "+string(b), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.peticiones[nombre]++
		data := map[string]any{}
		// Cosmo junta las selecciones repetidas en fragmentos con nombre.
		for _, sel := range expandir(q.Operations[0].SelectionSet, q.Fragments) {
			campo, ok := sel.(*ast.Field)
			if !ok {
				http.Error(w, "fragmento en la raíz: "+p.Query, http.StatusBadRequest)
				return
			}
			// Cosmo junta varias entidades en una petición: `f1: _entities(representations: $r1) @include(if: $i1)`.
			if d := campo.Directives.ForName("include"); d != nil && p.Variables[d.Arguments.ForName("if").Value.Raw] != true {
				continue
			}
			if campo.Name != "_entities" {
				s.campo(data, s.esquema.Query, campo)
				continue
			}
			reps, _ := p.Variables[campo.Arguments.ForName("representations").Value.Raw].([]any)
			entidades := make([]any, len(reps))
			for i, rep := range reps {
				tipo, _ := rep.(map[string]any)["__typename"].(string)
				entidades[i] = s.objeto(s.esquema.Types[tipo], campo.SelectionSet)
			}
			data[campo.Alias] = entidades
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
}

// expandir cambia cada `...F` por su fragmento en línea.
func expandir(sel ast.SelectionSet, fragmentos ast.FragmentDefinitionList) ast.SelectionSet {
	out := make(ast.SelectionSet, len(sel))
	for i, x := range sel {
		switch x := x.(type) {
		case *ast.Field:
			x.SelectionSet = expandir(x.SelectionSet, fragmentos)
			out[i] = x
		case *ast.InlineFragment:
			x.SelectionSet = expandir(x.SelectionSet, fragmentos)
			out[i] = x
		case *ast.FragmentSpread:
			f := fragmentos.ForName(x.Name)
			out[i] = &ast.InlineFragment{TypeCondition: f.TypeCondition, SelectionSet: expandir(f.SelectionSet, fragmentos)}
		}
	}
	return out
}

func (s *simulado) objeto(tipo *ast.Definition, sel ast.SelectionSet) map[string]any {
	out := map[string]any{}
	for _, x := range sel {
		switch x := x.(type) {
		case *ast.Field:
			s.campo(out, tipo, x)
		case *ast.InlineFragment:
			if x.TypeCondition == "" || x.TypeCondition == tipo.Name {
				for k, v := range s.objeto(tipo, x.SelectionSet) {
					out[k] = v
				}
			}
		}
	}
	return out
}

func (s *simulado) campo(out map[string]any, tipo *ast.Definition, c *ast.Field) {
	if c.Name == "__typename" {
		out[c.Alias] = tipo.Name
		return
	}
	if def := tipo.Fields.ForName(c.Name); def != nil { // si no está en el esquema, falta en la respuesta y el router da error
		out[c.Alias] = s.valor(def.Type, c.SelectionSet)
	}
}

func (s *simulado) valor(t *ast.Type, sel ast.SelectionSet) any {
	if t.Elem != nil {
		lista := make([]any, s.filas)
		for i := range lista {
			lista[i] = s.valor(t.Elem, sel)
		}
		return lista
	}
	def := s.esquema.Types[t.NamedType]
	switch def.Kind {
	case ast.Object:
		return s.objeto(def, sel)
	case ast.Enum:
		return def.EnumValues[0].Name
	}
	switch def.Name {
	case "Int":
		return 1
	case "Boolean":
		return true
	case "ID": // distinto en cada fila: el router junta las entidades repetidas
		s.id++
		return fmt.Sprintf("01938f00-0000-7000-8000-%012d", s.id)
	}
	return "1"
}

// variables: un valor para cada una; no se usa el del documento para probar también las opcionales.
func (s *simulado) variables(op *ast.OperationDefinition) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{}
	for _, v := range op.VariableDefinitions {
		out[v.Variable] = s.entrada(v.Type)
	}
	return out
}

// entrada: como valor, pero un input lleva todos sus campos.
func (s *simulado) entrada(t *ast.Type) any {
	if t.Elem != nil {
		return []any{s.entrada(t.Elem)}
	}
	def := s.esquema.Types[t.NamedType]
	if def.Kind != ast.InputObject {
		return s.valor(t, nil)
	}
	out := map[string]any{}
	for _, f := range def.Fields {
		out[f.Name] = s.entrada(f.Type)
	}
	return out
}
