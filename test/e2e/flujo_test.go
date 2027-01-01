//go:build e2e

package e2e_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

const prefijo = "E2EGQL-"

// La búsqueda de Nueva venta: catalogo + precios en una petición (design §4).
const qBuscar = `query NuevaVenta_BuscarProductos($buscar: String!, $lista: ID!) {
  productos(buscar: $buscar, tamano: 20) {
    total
    items { id nombre categoria { nombre } promocionVigente { id } unidades { id factor precio(listaId: $lista) { valorUnitario precioConImpuesto lista { id } } } }
  }
}`

// limpiar borra de B lo creado con prefijo, también en corridas abortadas.
func limpiar(t *testing.T) {
	t.Helper()
	const prod = "(SELECT id FROM productos WHERE tenant_id = $2 AND starts_with(codigo, $1))"
	const lista = "(SELECT id FROM listas_precios WHERE tenant_id = $2 AND starts_with(nombre, $1))"
	const promo = "(SELECT id FROM promociones WHERE tenant_id = $2 AND starts_with(nombre, $1))"
	for svc, consultas := range map[string][]string{
		"precios": {
			"DELETE FROM items_lista WHERE lista_id IN " + lista,
			"DELETE FROM lista_establecimientos WHERE lista_id IN " + lista,
			"DELETE FROM listas_precios WHERE tenant_id = $2 AND starts_with(nombre, $1)",
			"DELETE FROM promocion_establecimientos WHERE promocion_id IN " + promo,
			"DELETE FROM promociones WHERE tenant_id = $2 AND starts_with(nombre, $1)",
		},
		// La réplica no se entera: aquí los establecimientos se borran sin pasar por la API.
		"inventario":   {"DELETE FROM r_establecimientos WHERE tenant_id = $2 AND starts_with(codigo, $1)"},
		"clientes":     {"DELETE FROM clientes WHERE tenant_id = $2 AND starts_with(nombre, $1)"},
		"organizacion": {"DELETE FROM establecimientos WHERE tenant_id = $2 AND starts_with(codigo, $1)"},
		"catalogo": {
			"DELETE FROM producto_unidades WHERE producto_id IN " + prod,
			"DELETE FROM productos WHERE tenant_id = $2 AND starts_with(codigo, $1)",
			"DELETE FROM unidades_medida WHERE tenant_id = $2 AND starts_with(nombre, $1)",
			"DELETE FROM categorias WHERE tenant_id = $2 AND starts_with(nombre, $1)",
			"DELETE FROM marcas WHERE tenant_id = $2 AND starts_with(nombre, $1)",
			"DELETE FROM presentaciones WHERE tenant_id = $2 AND starts_with(nombre, $1)",
		},
	} {
		enB(t, svc, "owner", func(ctx context.Context, tx pgx.Tx) error {
			for _, q := range consultas {
				if _, err := tx.Exec(ctx, q, prefijo, kc.TenantB); err != nil {
					return fmt.Errorf("%s: %w", q, err)
				}
			}
			return nil
		})
	}
}

// prepararB deja la empresa B (en la semilla solo existe en el IdP) con el IGV vigente,
// también en la réplica de precios.
func prepararB(t *testing.T, s sesion, hoy string) {
	t.Helper()
	c := conectar(t, "organizacion", "plataforma")
	defer func() { _ = c.Close(context.WithoutCancel(t.Context())) }()
	if _, err := c.Exec(t.Context(), `INSERT INTO empresas (id, ruc, razon_social, direccion_fiscal, ubigeo, estado)
	    VALUES ($1, '20999999992', 'Empresa B (semilla e2e)', 'Av. Prueba 1', '150101', 'ACTIVA')
	    ON CONFLICT (id) DO NOTHING`, kc.TenantB); err != nil {
		t.Fatal(err)
	}
	const vigente = `SELECT EXISTS (SELECT 1 FROM %s WHERE codigo_tributo = 'IGV' AND predeterminada
	    AND porcentaje = 18 AND $1::date BETWEEN vigente_desde AND coalesce(vigente_hasta, 'infinity'))`
	if !existe(t, "organizacion", fmt.Sprintf(vigente, "tasas_impuesto"), hoy) {
		s.crear(t, "/organizacion/tasas-impuesto", obj{
			"codigoTributo": "IGV", "nombre": "IGV 18 %", "porcentaje": "18.00", "vigenteDesde": hoy, "predeterminada": true,
		})
	}
	esperar(t, "el IGV de B en la réplica de precios", 20*time.Second, func() bool {
		return existe(t, "precios", fmt.Sprintf(vigente, "r_tasas"), hoy)
	})
}

func TestE2E_Flujo(t *testing.T) {
	limpiar(t)
	defer limpiar(t)
	b := sesion{base: "https://app." + dominio(t), c: clienteHTTP(t)}

	// 1. Sin token, 401 en el borde.
	if e, r := b.enviar(t, http.MethodPost, "/graphql", nil, obj{"query": "{ horaServidor }"}); e != http.StatusUnauthorized {
		t.Fatalf("sin token = %d %s", e, r)
	}
	idp := kc.Nuevo(t, "https://auth."+dominio(t)+"/realms/sisventas", b.c)
	a := b
	b.tok, a.tok = idp.Token(t, kc.AdminB), idp.Token(t, kc.VendA)

	// 2. Un producto de B con precio, por la API de cada servicio.
	hoy := time.Now().In(time.FixedZone("America/Lima", -5*60*60)).Format(time.DateOnly)
	prepararB(t, b, hoy)
	marca := prefijo + strings.ToUpper(uuid.NewString()[:8])
	cat := b.crear(t, "/catalogo/categorias", obj{"nombre": marca})
	und := b.crear(t, "/catalogo/unidades-medida", obj{"nombre": marca, "abreviatura": "G" + marca[len(prefijo):], "codigoSunat": "BX"})
	var prod struct {
		ID       string
		Unidades []struct{ ID string }
	}
	b.api(t, http.MethodPost, "/catalogo/productos", obj{
		"codigo": marca, "nombre": "Papel " + marca, "categoriaId": cat, "afectacionIgv": "10",
		"unidades": []obj{{"unidadMedidaId": und, "factor": "1", "esBase": true}},
	}, http.StatusCreated, &prod)
	esperar(t, "el producto en la réplica de precios", 20*time.Second, func() bool {
		return existe(t, "precios", "SELECT EXISTS (SELECT 1 FROM r_productos WHERE id = $1)", prod.ID)
	})
	lista := b.crear(t, "/precios/listas", obj{"nombre": marca, "vigenteDesde": hoy})
	b.api(t, http.MethodPut, "/precios/listas/"+lista+"/items", obj{
		"items": []obj{{"productoId": prod.ID, "productoUnidadId": prod.Unidades[0].ID, "valor": "10"}},
	}, http.StatusOK, nil)

	// 3. Una petición compone catalogo y precios.
	type pagina struct {
		Productos struct {
			Total int
			Items []struct {
				ID        string
				Categoria struct{ Nombre string }
				Unidades  []struct {
					Precio *struct {
						ValorUnitario, PrecioConImpuesto string
						Lista                            struct{ ID string }
					}
				}
			}
		}
	}
	var p pagina
	b.leer(t, qBuscar, obj{"buscar": marca, "lista": lista}, &p)
	if p.Productos.Total != 1 || p.Productos.Items[0].ID != prod.ID || p.Productos.Items[0].Categoria.Nombre != marca {
		t.Fatalf("productos de B = %+v", p)
	}
	if pr := p.Productos.Items[0].Unidades[0].Precio; pr == nil || pr.Lista.ID != lista ||
		!strings.HasPrefix(pr.ValorUnitario, "10") || !strings.HasPrefix(pr.PrecioConImpuesto, "11.8") {
		t.Fatalf("precio = %+v", pr)
	}
	// Los otros dos subgrafos.
	var otros struct {
		HoraServidor string
		Clientes     struct{ Total *int }
		Modulos      *struct{ Caja bool }
	}
	b.leer(t, `{ horaServidor modulos { caja } clientes { total } }`, nil, &otros)
	if otros.HoraServidor == "" || otros.Clientes.Total == nil || otros.Modulos == nil {
		t.Fatalf("organizacion y clientes = %+v", otros)
	}

	// 4. A no ve el producto de B, aunque lo pida por id o falsee las cabeceras del borde.
	var pa pagina
	a.leer(t, qBuscar, obj{"buscar": marca, "lista": lista}, &pa)
	if pa.Productos.Total != 0 {
		t.Fatalf("A ve productos de B: %+v", pa)
	}
	e, r := a.enviar(t, http.MethodPost, "/graphql", map[string]string{"X-Tenant-Id": kc.TenantB.String()},
		obj{"query": `query($id: ID!) { producto(id: $id) { id nombre } }`, "variables": obj{"id": prod.ID}})
	if e != http.StatusOK || strings.Contains(string(r), marca) {
		t.Fatalf("A pide el producto de B = %d %s", e, r)
	}

	// 5. Más de 64 KB no llega al router (R166).
	relleno := func(kb int) obj { return obj{"query": "{ horaServidor } #" + strings.Repeat("x", kb<<10)} }
	if e, r := b.enviar(t, http.MethodPost, "/graphql", nil, relleno(63)); e != http.StatusOK {
		t.Errorf("63 KB = %d %s", e, r)
	}
	if e, _ := b.enviar(t, http.MethodPost, "/graphql", nil, relleno(65)); e != http.StatusRequestEntityTooLarge {
		t.Errorf("65 KB = %d, se esperaba 413", e)
	}

	// 6. /graphql/ws no sirve de atajo para saltar ForwardAuth y los 64 KB.
	ws := map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}
	for nombre, cab := range map[string]map[string]string{"POST": nil, "POST con Upgrade": ws} {
		if e, r := b.enviar(t, http.MethodPost, "/graphql/ws", cab, obj{"query": "{ horaServidor }"}); e != http.StatusNotFound {
			t.Errorf("%s /graphql/ws = %d %s, se esperaba 404", nombre, e, r)
		}
	}
	// Sin Connection, Traefik reenviaría un GET normal. Y en /graphql, la URL no cuenta para los 64 KB.
	for _, x := range []struct {
		ruta string
		cab  map[string]string
	}{{"/graphql/ws", map[string]string{"Upgrade": "websocket"}}, {"/graphql/ws", map[string]string{"Upgrade": "websocket", "Connection": "keep-alive"}}, {"/graphql", nil}} {
		if e := b.consultaGET(t, x.ruta, x.cab); e != http.StatusNotFound {
			t.Errorf("GET %s %v = %d, se esperaba 404", x.ruta, x.cab, e)
		}
	}
	// Firefox manda Connection: keep-alive, Upgrade.
	nonce := uuid.New()
	if e := b.consultaGET(t, "/graphql/ws", map[string]string{"Upgrade": "websocket", "Connection": "keep-alive, Upgrade",
		"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": base64.StdEncoding.EncodeToString(nonce[:]), "Sec-WebSocket-Protocol": "graphql-transport-ws"}); e != http.StatusSwitchingProtocols {
		t.Errorf("handshake con varios valores en Connection = %d, se esperaba 101", e)
	}

	// 7. WebSocket por Traefik: el token va en connection_init.
	if m, err := consultaWS(t, b, b.tok); err != nil || !strings.Contains(m, "horaServidor") {
		t.Errorf("WebSocket con token = %q, %v", m, err)
	}
	for nombre, tok := range map[string]string{"sin token": "", "token alterado": b.tok[:len(b.tok)-8] + "AAAAAAAA"} {
		if m, err := consultaWS(t, b, tok); err == nil || strings.Contains(m, "horaServidor") {
			t.Errorf("WebSocket %s = %q, %v; se esperaba error y cierre", nombre, m, err)
		}
	}
}

// consultaWS devuelve los payload recibidos y, si el router cerró antes de terminar, el error.
func consultaWS(t *testing.T, s sesion, tok string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, res, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(s.base, "https")+"/graphql/ws",
		&websocket.DialOptions{HTTPClient: &http.Client{Transport: s.c.Transport}, Subprotocols: []string{"graphql-transport-ws"}})
	if err != nil {
		t.Fatalf("abrir /graphql/ws: %v", err)
	}
	if res.Body != nil {
		defer func() { _ = res.Body.Close() }()
	}
	defer func() { _ = c.CloseNow() }()
	type msg struct {
		ID      string `json:"id,omitempty"`
		Type    string `json:"type"`
		Payload any    `json:"payload,omitempty"`
	}
	init := obj{}
	if tok != "" {
		init["Authorization"] = "Bearer " + tok
	}
	_ = wsjson.Write(ctx, c, msg{Type: "connection_init", Payload: init})
	_ = wsjson.Write(ctx, c, msg{ID: "1", Type: "subscribe", Payload: obj{"query": "{ horaServidor }"}})
	var recibido strings.Builder
	for {
		var m msg
		if err := wsjson.Read(ctx, c, &m); err != nil {
			if ctx.Err() != nil {
				t.Fatalf("la conexión siguió abierta: %s", recibido.String())
			}
			return recibido.String(), err
		}
		p, _ := json.Marshal(m.Payload)
		recibido.Write(p)
		if m.Type == "complete" {
			return recibido.String(), nil
		}
	}
}
