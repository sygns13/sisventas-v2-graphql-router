//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

// consultaNuevaVenta es la operación persistida NuevaVenta_BuscarProductos más lo que aún no pide: el disponible, que agrega
// la pantalla (14 T9; R554). Cuando el documento lo traiga, se usa tal cual.
func consultaNuevaVenta(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../operaciones.lock")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Actual struct{ Operaciones map[string]string }
	}
	if err := json.Unmarshal(b, &lock); err != nil {
		t.Fatal(err)
	}
	if b, err = os.ReadFile("../../ops/operaciones/" + lock.Actual.Operaciones["NuevaVenta_BuscarProductos"] + ".json"); err != nil {
		t.Fatal(err)
	}
	var op struct{ Body string }
	if err := json.Unmarshal(b, &op); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(op.Body, "existencias(") {
		return op.Body
	}
	q := strings.NewReplacer("$establecimientoId: ID,", "$establecimientoId: ID!,",
		"promocionVigente(", "existencias(establecimientoId: $establecimientoId) { disponibleBase estado __typename }\n      promocionVigente(").Replace(op.Body)
	if !strings.Contains(q, "$establecimientoId: ID!,") || !strings.Contains(q, "existencias(") {
		t.Fatalf("la operación cambió, revisar consultaNuevaVenta:\n%s", op.Body)
	}
	return q
}

const (
	sinteticos        = 10_000 // como CAT-NF1
	prefijoSinteticos = prefijo + "S"
)

var (
	palabras  = []string{"Papel", "Lápiz", "Cuaderno", "Jabón", "Aceite", "Arroz", "Azúcar", "Café", "Leche", "Galleta", "Champú", "Detergente", "Pañal", "Atún", "Fideo", "Lejía", "Cartón", "Tijera", "Regla", "Plumón"}
	calidades = []string{"clásico", "premium", "económico", "familiar", "escolar", "industrial", "orgánico"}
)

// GQL-NF2: la búsqueda de Nueva venta (catalogo + precios + inventario, 20 resultados) por Traefik, con 10 000 productos en la
// empresa: p95 < 250 ms. Cada respuesta tiene que venir completa.
func TestE2E_BusquedaNuevaVenta(t *testing.T) {
	limpiarSinteticos(t)
	limpiar(t)
	defer limpiar(t)
	defer limpiarSinteticos(t)
	b := sesion{base: "https://app." + dominio(t), c: clienteHTTP(t)}
	idp := kc.Nuevo(t, "https://auth."+dominio(t)+"/realms/sisventas", b.c)
	b.tok = idp.Token(t, kc.AdminB)
	prepararB(t, b, time.Now().In(time.FixedZone("America/Lima", -5*60*60)).Format(time.DateOnly))
	encenderPromociones(t, b)
	est := encenderInventario(t, b)
	cargarSinteticos(t, est)

	// Una palabra da 500 productos; con la calidad, 71 o 72. Con y sin tilde.
	buscar := []string{"jabon", "AZUCAR", "plumon", "cafe premium", "lápiz escolar"}
	for _, p := range palabras {
		buscar = append(buscar, p, p+" "+calidades[len(buscar)%len(calidades)])
	}
	lista, _ := json.Marshal(buscar)
	js, err := filepath.Abs("busqueda.js")
	if err != nil {
		t.Fatal(err)
	}
	host := "app." + dominio(t)
	salida := docker(t, 90*time.Second, []string{"TOKEN=" + idp.Token(t, kc.AdminB), "CONSULTA=" + consultaNuevaVenta(t), "BUSCAR=" + string(lista)},
		"run", "--rm", "--add-host", host+":host-gateway", "-e", "TOKEN", "-e", "CONSULTA", "-e", "BUSCAR", "-e", "ESTABLECIMIENTO="+est,
		"-e", "URL=https://"+host+":"+env(t, "SV_HTTPS_PORT", "443")+"/graphql", "-e", "K6_NO_USAGE_REPORT=true",
		"-v", js+":/busqueda.js:ro", env(t, "SV_IMG_K6", ""), "run", "--quiet", "/busqueda.js")
	var r struct {
		Med, P95, Max     float64
		Errores, Omitidas int
	}
	i := strings.LastIndex(salida, `{"med"`)
	if i < 0 {
		t.Fatalf("salida de k6: %s", salida)
	}
	if err := json.Unmarshal([]byte(salida[i:]), &r); err != nil {
		t.Fatalf("%v: %s", err, salida)
	}
	t.Logf("búsqueda de Nueva venta, %d productos, 20/s durante 30 s: med %.1f ms, p95 %.1f ms, máximo %.1f ms", sinteticos, r.Med, r.P95, r.Max)
	if r.Errores != 0 || r.Omitidas != 0 {
		t.Errorf("%d respuestas incompletas o con error y %d peticiones omitidas: %s", r.Errores, r.Omitidas, salida)
	}
	if r.P95 == 0 || r.P95 >= 250 {
		t.Errorf("GQL-NF2: p95 %.1f ms, el máximo es 250", r.P95)
	}
}

// cargarSinteticos deja los productos en las bases de los tres servicios, como si ya se hubieran replicado (por la API serían
// decenas de miles de eventos). Los ids salen del número: son los mismos en las tres.
func cargarSinteticos(t *testing.T, est string) {
	t.Helper()
	// $1 tenant, $2 prefijo, $3 cantidad, $4 palabras, $5 calidades
	const (
		id     = "md5($2::text || '%s' || %s)::uuid"
		codigo = "$2::text || lpad(g::text, 5, '0')"
		nombre = `($4::text[])[1 + g % cardinality($4::text[])] || ' ' || ($5::text[])[1 + g % cardinality($5::text[])] || ' ' ||
			(50 * (1 + g % 13)) || ' g lote ' || left(md5(g::text), 6)`
		serie = "generate_series(1, $3::int) g"
	)
	uuidDe := func(tipo, n string) string { return fmt.Sprintf(id, tipo, n) }
	prod, cat := uuidDe("p", "g"), uuidDe("c", "(g % 40)")
	// Cada producto tiene unidad base y caja de 12.
	unidad, medida := uuidDe("u", "g || '-' || u.n"), uuidDe("m", "u.n")
	const unidades = serie + ", (VALUES (1, 'Unidad', 'NIU', 1, true), (2, 'Caja', 'BX', 12, false)) u(n, nombre, sunat, factor, base)"
	todo := []any{kc.TenantB, prefijoSinteticos, sinteticos, palabras, calidades}
	cargar := func(svc string, sentencias ...string) {
		enB(t, svc, "owner", func(ctx context.Context, tx pgx.Tx) error {
			for _, s := range sentencias {
				// Todos los parámetros con tipo, aunque la sentencia no los use.
				s = "WITH p AS (SELECT $1::uuid, $2::text, $3::int, $4::text[], $5::text[]) " + s
				if _, err := tx.Exec(ctx, s, todo...); err != nil {
					return fmt.Errorf("%s: %w", s, err)
				}
			}
			_, err := tx.Exec(ctx, "ANALYZE")
			return err
		})
	}
	cargar("catalogo",
		"INSERT INTO categorias (id, tenant_id, nombre) SELECT "+cat+", $1, $2 || g FROM generate_series(0, 39) g",
		"INSERT INTO unidades_medida (id, tenant_id, nombre, abreviatura, codigo_sunat) SELECT "+medida+
			", $1, $2 || u.nombre, 'SNT' || u.n, u.sunat FROM (VALUES (1, 'Unidad', 'NIU'), (2, 'Caja', 'BX')) u(n, nombre, sunat)",
		"INSERT INTO productos (id, tenant_id, codigo, nombre, categoria_id, afectacion_igv) SELECT "+prod+", $1, "+codigo+", "+nombre+", "+cat+
			", (ARRAY['10', '20', '30'])[1 + g % 3] FROM "+serie,
		"INSERT INTO producto_unidades (id, tenant_id, producto_id, unidad_medida_id, factor, es_base) SELECT "+unidad+", $1, "+prod+", "+medida+
			", u.factor, u.base FROM "+unidades,
	)
	lista, promo := uuidDe("l", "1"), uuidDe("o", "1")
	cargar("precios",
		"INSERT INTO r_productos (tenant_id, id, codigo, nombre, categoria_id, afectacion_igv, icbper, activo, version) SELECT $1, "+prod+", "+
			codigo+", "+nombre+", "+cat+", (ARRAY['10', '20', '30'])[1 + g % 3], false, true, 1 FROM "+serie,
		"INSERT INTO r_producto_unidades (tenant_id, id, producto_id, nombre, abreviatura, factor, es_base, activo) SELECT $1, "+unidad+", "+prod+
			", u.nombre, 'SNT' || u.n, u.factor, u.base, true FROM "+unidades,
		"INSERT INTO listas_precios (id, tenant_id, nombre, vigente_desde) SELECT "+lista+", $1, $2, current_date - 2",
		"INSERT INTO lista_establecimientos (tenant_id, lista_id, establecimiento_id) SELECT $1, "+lista+", '"+est+"'::uuid",
		"INSERT INTO items_lista (id, tenant_id, lista_id, producto_id, producto_unidad_id, valor) SELECT "+uuidDe("i", "g || '-' || u.n")+
			", $1, "+lista+", "+prod+", "+unidad+", (1 + g % 90) * u.factor FROM "+unidades,
		`INSERT INTO promociones (id, tenant_id, nombre, tipo, regla, beneficio_tipo, beneficio_valor, vigente_desde, vigente_hasta)
			SELECT `+promo+", $1, $2, 'CATEGORIA', jsonb_build_object('categoriaIds', jsonb_agg("+cat+`)), 'PORCENTAJE', 5,
			now() - interval '1 hour', now() + interval '1 hour' FROM generate_series(0, 39) g`,
	)
	cargar("inventario",
		"INSERT INTO r_productos (tenant_id, id, codigo, nombre, controla_lotes, stock_minimo, categoria_id, activo, version) SELECT $1, "+prod+", "+
			codigo+", "+nombre+", false, 5, "+cat+", true, 1 FROM "+serie,
		"INSERT INTO r_producto_unidades (tenant_id, id, producto_id, nombre, abreviatura, codigo_sunat, factor, es_base, activo) SELECT $1, "+unidad+
			", "+prod+", u.nombre, 'SNT' || u.n, u.sunat, u.factor, u.base, true FROM "+unidades,
		"INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico, costo_promedio) SELECT $1, "+prod+", '"+est+"'::uuid, g % 50, 1 FROM "+serie,
	)
}

// limpiarSinteticos quita lo que cargarSinteticos dejó en las réplicas y en las existencias; el resto lo quita limpiar.
func limpiarSinteticos(t *testing.T) {
	t.Helper()
	const prod = "(SELECT id FROM r_productos WHERE tenant_id = $2 AND starts_with(codigo, $1))"
	for svc, consultas := range map[string][]string{
		"inventario": {"DELETE FROM existencias WHERE producto_id IN " + prod},
		"precios":    nil,
	} {
		consultas = append(consultas, "DELETE FROM r_producto_unidades WHERE producto_id IN "+prod,
			"DELETE FROM r_productos WHERE tenant_id = $2 AND starts_with(codigo, $1)")
		enB(t, svc, "owner", func(ctx context.Context, tx pgx.Tx) error {
			for _, q := range consultas {
				if _, err := tx.Exec(ctx, q, prefijoSinteticos, kc.TenantB); err != nil {
					return fmt.Errorf("%s: %w", q, err)
				}
			}
			return nil
		})
	}
}
