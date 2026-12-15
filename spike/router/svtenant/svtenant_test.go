package svtenant

import (
	"testing"

	"github.com/wundergraph/cosmo/router/pkg/authentication"
)

const tA = "01938f00-0000-7000-8000-00000000e00a"

func TestReescribirSubjects(t *testing.T) {
	casos := []struct {
		nombre string
		in     []string
		quiere string
		err    bool
	}{
		{"marcador", []string{"ui._tenant_.ventas.resultado.v1"}, "ui." + tA + ".ventas.resultado.v1", false},
		{"ui sin marcador", []string{"ui.otro.ventas.resultado.v1"}, "", true},
		{"ui con dos marcadores", []string{"ui._tenant_._tenant_.x"}, "", true},
		{"fuera de ui sin marcador", []string{"interno.x"}, "interno.x", false},
		{"marcador como subcadena no cuenta", []string{"ui.x_tenant_y.z"}, "", true},
		{"comodín * por argumento", []string{"ui._tenant_.ventas.resultado.*"}, "", true},
		{"comodín > por argumento", []string{"ui._tenant_.ventas.resultado.>"}, "", true},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			got, err := ReescribirSubjects(c.in, tA)
			if c.err {
				if err == nil {
					t.Fatalf("se esperaba error, salió %v", got)
				}
				return
			}
			if err != nil || got[0] != c.quiere {
				t.Fatalf("got %v err %v; quiere %s", got, err, c.quiere)
			}
		})
	}
}

type authFalsa map[string]any

func (a authFalsa) Authenticator() string         { return "x" }
func (a authFalsa) Claims() authentication.Claims { return authentication.Claims(a) }
func (a authFalsa) SetScopes([]string)            {}
func (a authFalsa) Scopes() []string              { return nil }

func TestTenantDe(t *testing.T) {
	ok := authFalsa{"tenant": map[string]any{tA: map[string]any{}}}
	if got, err := TenantDe(ok); err != nil || got != tA {
		t.Fatalf("got %q %v", got, err)
	}
	malos := map[string]authFalsa{
		"sin tenant":       {},
		"dos tenants":      {"tenant": map[string]any{tA: 1, "01938f00-0000-7000-8000-00000000e00b": 1}},
		"tenant comodín":   {"tenant": map[string]any{"*": 1}},
		"tenant con punto": {"tenant": map[string]any{"a.b": 1}},
		"tenant string":    {"tenant": tA},
	}
	for n, a := range malos {
		if _, err := TenantDe(a); err == nil {
			t.Errorf("%s: se esperaba error", n)
		}
	}
}
