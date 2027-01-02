//go:build e2e

package e2e_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

// stockActualizado de punta a punta (07-inventario T8, INV-NF4): movimiento por REST → outbox de inventario → NATS →
// router → Traefik → navegador, en menos de 2 s y solo para su empresa. El aviso trae la clave; la pantalla vuelve a leer con
// la búsqueda de Nueva venta, que compone catalogo, precios e inventario en una petición (13-graphql-lectura T6).
//
// Usa el router del stack. Con SV_E2E_SUPERGRAFO=<supergrafo.json>, una copia con ese supergrafo (para probar una versión de
// contratos antes de publicarla). La semilla tiene el módulo apagado en B: se enciende en la base mientras dura la prueba.
func TestE2E_StockActualizado(t *testing.T) {
	limpiar(t)
	defer limpiar(t)
	b := sesion{base: "https://app." + dominio(t), c: clienteHTTP(t)}
	issuer := "https://auth." + dominio(t) + "/realms/sisventas"
	idp := kc.Nuevo(t, issuer, b.c)
	b.tok = idp.Token(t, kc.AdminB)
	hoy := time.Now().In(time.FixedZone("America/Lima", -5*60*60)).Format(time.DateOnly)
	prepararB(t, b, hoy)
	ws := b
	if ruta := os.Getenv("SV_E2E_SUPERGRAFO"); ruta != "" {
		sup, err := os.ReadFile(ruta) //nolint:gosec // G304: lo elige quien corre la prueba
		if err != nil {
			t.Fatal(err)
		}
		ws.base = routerDePrueba(t, sup, issuer, "http://keycloak:8080/realms/sisventas/protocol/openid-connect/certs")
	}
	a := ws
	a.tok = idp.Token(t, kc.VendA)

	marca := prefijo + strings.ToUpper(uuid.NewString()[:8])
	cat := b.crear(t, "/catalogo/categorias", obj{"nombre": marca})
	und := b.crear(t, "/catalogo/unidades-medida", obj{"nombre": marca, "abreviatura": "S" + marca[len(prefijo):], "codigoSunat": "NIU"})
	var prod struct {
		ID       string
		Unidades []struct{ ID string }
	}
	b.api(t, http.MethodPost, "/catalogo/productos", obj{
		"codigo": marca, "nombre": "Tinta " + marca, "categoriaId": cat, "afectacionIgv": "10",
		"unidades": []obj{{"unidadMedidaId": und, "factor": "1", "esBase": true}},
	}, http.StatusCreated, &prod)
	esperar(t, "el producto en las réplicas de inventario y precios", 20*time.Second, func() bool {
		const replica = "SELECT EXISTS (SELECT 1 FROM r_productos WHERE id = $1)"
		return existe(t, "inventario", replica, prod.ID) && existe(t, "precios", replica, prod.ID)
	})
	lista := b.crear(t, "/precios/listas", obj{"nombre": marca, "vigenteDesde": hoy})
	b.api(t, http.MethodPut, "/precios/listas/"+lista+"/items", obj{
		"items": []obj{{"productoId": prod.ID, "productoUnidadId": prod.Unidades[0].ID, "valor": "10"}},
	}, http.StatusOK, nil)
	est := encenderInventario(t, b)

	const aviso = `subscription Inventario_Stock($e: ID!) { stockActualizado(establecimientoId: $e) { establecimiento { id } } }`
	suyo, ajeno := suscribir(t, ws, aviso, obj{"e": est}), suscribir(t, a, aviso, obj{"e": est})
	esperar(t, "las suscripciones en NATS", 20*time.Second, func() bool {
		return escucha(t, fmt.Sprintf("ui.%s.inventario.stock.%s", kc.TenantB, est)) && escucha(t, fmt.Sprintf("ui.%s.inventario.stock.%s", kc.TenantA, est))
	})
	mover := func(tipo, motivo string) {
		t.Helper()
		b.api(t, http.MethodPost, "/inventario/movimientos", obj{
			"tipo": tipo, "establecimientoId": est, "motivoCodigo": motivo,
			"lineas": []obj{{"productoId": prod.ID, "productoUnidadId": prod.Unidades[0].ID, "cantidad": "7"}},
		}, http.StatusCreated, nil)
	}
	recibir := func() {
		t.Helper()
		inicio := time.Now()
		select {
		case m := <-suyo:
			if want := fmt.Sprintf(`next{"data":{"stockActualizado":{"establecimiento":{"id":%q}}}}`, est); m != want {
				t.Errorf("recibió %s\nse esperaba %s", m, want)
			}
			if d := time.Since(inicio); d > 2*time.Second {
				t.Errorf("el aviso tardó %v", d)
			} else {
				t.Logf("el aviso llegó %v después de la respuesta REST", d)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no llegó el aviso")
		}
	}
	// Lo que hace la pantalla al recibir el aviso. Por WebSocket: a la copia de prueba, Traefik solo le lleva esa ruta.
	consulta := consultaNuevaVenta(t)
	leer := func(disponible, estado string) {
		t.Helper()
		select {
		case m := <-suscribir(t, ws, consulta, obj{"buscar": marca, "establecimientoId": est, "listaId": lista}):
			var r struct {
				Data struct {
					Productos struct {
						Items []struct {
							ID       string
							Unidades []struct {
								Precio *struct{ ValorUnitario, PrecioConImpuesto string }
							}
							Existencias *struct{ DisponibleBase, Estado string }
						}
					}
				}
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(m, "next")), &r); err != nil || len(r.Data.Productos.Items) != 1 {
				t.Fatalf("búsqueda de Nueva venta: %v: %s", err, m)
			}
			p := r.Data.Productos.Items[0]
			if p.ID != prod.ID || len(p.Unidades) != 1 || p.Unidades[0].Precio == nil || p.Existencias == nil ||
				p.Unidades[0].Precio.ValorUnitario != "10" || p.Unidades[0].Precio.PrecioConImpuesto != "11.8" ||
				p.Existencias.DisponibleBase != disponible || p.Existencias.Estado != estado {
				t.Errorf("recibió %s\nse esperaba precio 10 / 11.8, disponible %s y estado %s", m, disponible, estado)
			}
		case <-time.After(10 * time.Second):
			t.Error("la búsqueda de Nueva venta no respondió")
		}
	}
	mover("INGRESO_LIBRE", "STOCK_INICIAL")
	recibir()
	leer("7", "OK")
	mover("RETIRO", "MERMA")
	recibir()
	leer("0", "AGOTADO")
	select {
	case m := <-ajeno:
		t.Errorf("el aviso de B llegó a A: %s", m)
	case <-time.After(500 * time.Millisecond):
	}
}

// estInventario: establecimiento de B que solo existe en la réplica de Inventario mientras dura la prueba.
const estInventario = "01938f00-0000-7000-8000-0000000e2e07"

// encenderInventario deja ACTIVO el inventario de B, con un establecimiento y con todos asignados al admin, y al terminar deja
// todo como estaba. En un stack limpio (la CI), B y sus usuarios solo existen en el IdP: Inventario no tiene su estado, sus
// establecimientos ni sus usuarios, y sin ellos rechaza al admin (07-inventario H-INV-11).
func encenderInventario(t *testing.T, admin sesion) string {
	t.Helper()
	asignarTodos(t, admin)
	var on bool
	var estado string
	enB(t, "inventario", "owner", func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, "SELECT modulo_on, estado FROM estado_tenant WHERE tenant_id = $1", kc.TenantB).Scan(&on, &estado)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO estado_tenant (tenant_id, modulo_on, estado, modulo_version) VALUES ($1, true, 'ACTIVO', 1)
			ON CONFLICT (tenant_id) DO UPDATE SET modulo_on = true, estado = 'ACTIVO'`, kc.TenantB); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO r_establecimientos (tenant_id, id, codigo, codigo_sunat, nombre, direccion, ubigeo, es_almacen, activo, version)
			VALUES ($1, $2, 'E2E-INV', '0000', 'E2E inventario', 'Av. Prueba 1', '150101', true, true, 1) ON CONFLICT DO NOTHING`, kc.TenantB, estInventario)
		return err
	})
	t.Cleanup(func() {
		enB(t, "inventario", "owner", func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "DELETE FROM r_establecimientos WHERE tenant_id = $1 AND id = $2", kc.TenantB, estInventario); err != nil {
				return err
			}
			if estado == "" { // no existía
				_, err := tx.Exec(ctx, "DELETE FROM estado_tenant WHERE tenant_id = $1", kc.TenantB)
				return err
			}
			_, err := tx.Exec(ctx, "UPDATE estado_tenant SET modulo_on = $2, estado = $3 WHERE tenant_id = $1", kc.TenantB, on, estado)
			return err
		})
	})
	return estInventario
}

// asignarTodos da al usuario todos los establecimientos en la réplica de Inventario, si no lo tiene ya, y lo quita al terminar.
func asignarTodos(t *testing.T, u sesion) {
	t.Helper()
	var claims struct{ Sub string }
	partes := strings.Split(u.tok, ".")
	if len(partes) != 3 {
		t.Fatal("el token no es un JWT")
	}
	b, err := base64.RawURLEncoding.DecodeString(partes[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &claims); err != nil || claims.Sub == "" {
		t.Fatalf("token sin sub: %v", err)
	}
	// Un inventario anterior a 07-inventario T11 no tiene la tabla ni comprueba los establecimientos.
	if !existe(t, "inventario", "SELECT to_regclass('r_usuarios') IS NOT NULL") {
		return
	}
	var nuevo bool
	enB(t, "inventario", "owner", func(ctx context.Context, tx pgx.Tx) error {
		r, err := tx.Exec(ctx, `INSERT INTO r_usuarios (tenant_id, usuario_id, todos_establecimientos, activo, version)
			VALUES ($1, $2, true, true, 1) ON CONFLICT DO NOTHING`, kc.TenantB, claims.Sub)
		nuevo = r.RowsAffected() == 1
		return err
	})
	t.Cleanup(func() {
		if !nuevo {
			return
		}
		enB(t, "inventario", "owner", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "DELETE FROM r_usuarios WHERE tenant_id = $1 AND usuario_id = $2", kc.TenantB, claims.Sub)
			return err
		})
	})
}
