//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

// Contrato de cada operación persistida (13 design §4): la imagen de producción, con las operaciones que trae dentro,
// contra los subgrafos reales y con datos de la empresa B. Una operación nueva necesita su caso aquí.
func TestE2E_Operaciones(t *testing.T) {
	limpiar(t)
	defer limpiar(t)
	b := sesion{base: "https://app." + dominio(t), c: clienteHTTP(t)}
	b.tok = kc.Nuevo(t, "https://auth."+dominio(t)+"/realms/sisventas", b.c).Token(t, kc.AdminB)
	hoy := time.Now().In(time.FixedZone("America/Lima", -5*60*60)).Format(time.DateOnly)
	prepararB(t, b, hoy)
	encenderPromociones(t, b)

	// Los datos: un producto con precio y promoción en un establecimiento, y un cliente.
	sufijo := strings.ToUpper(uuid.NewString()[:8])
	marca := prefijo + sufijo
	est := b.crear(t, "/organizacion/establecimientos", obj{
		"nombre": "Tienda " + marca, "codigo": marca, "codigoSunat": strconv.Itoa(1000 + rand.IntN(9000)), //nolint:gosec // G404: dato de prueba
		"esPuntoVenta": false, "esAlmacen": true, "direccion": "Jr. E2E 1", "ubigeo": "150101",
	})
	cat := b.crear(t, "/catalogo/categorias", obj{"nombre": marca})
	mar := b.crear(t, "/catalogo/marcas", obj{"nombre": marca})
	pre := b.crear(t, "/catalogo/presentaciones", obj{"nombre": marca})
	und := b.crear(t, "/catalogo/unidades-medida", obj{"nombre": marca, "abreviatura": "O" + sufijo, "codigoSunat": "BX"})
	var prod struct {
		ID       string
		Unidades []struct{ ID string }
	}
	b.api(t, http.MethodPost, "/catalogo/productos", obj{
		"codigo": marca, "nombre": "Papel " + marca, "categoriaId": cat, "marcaId": mar, "presentacionId": pre, "afectacionIgv": "10",
		"controlaLotes": true,
		"unidades":      []obj{{"unidadMedidaId": und, "factor": "1", "esBase": true}},
	}, http.StatusCreated, &prod)
	uni := prod.Unidades[0].ID
	esperar(t, "el producto y el establecimiento en las réplicas de precios", 20*time.Second, func() bool {
		return existe(t, "precios", `SELECT EXISTS (SELECT 1 FROM r_productos WHERE id = $1)
			AND EXISTS (SELECT 1 FROM r_establecimientos WHERE id = $2)`, prod.ID, est)
	})
	// La primera lista de una empresa es la predeterminada, que no admite establecimientos (R458).
	if !existe(t, "precios", "SELECT EXISTS (SELECT 1 FROM listas_precios WHERE predeterminada)") {
		b.crear(t, "/precios/listas", obj{"nombre": marca + " General", "vigenteDesde": hoy})
	}
	lista := b.crear(t, "/precios/listas", obj{"nombre": marca, "vigenteDesde": hoy, "establecimientoIds": []string{est}})
	b.api(t, http.MethodPut, "/precios/listas/"+lista+"/items", obj{
		"items": []obj{{"productoId": prod.ID, "productoUnidadId": uni, "valor": "10"}},
	}, http.StatusOK, nil)
	var items struct {
		ItemsLista struct{ Items []struct{ ID string } }
	}
	b.leer(t, "query($l: ID!) { itemsLista(listaId: $l) { items { id } } }", obj{"l": lista}, &items)
	item := items.ItemsLista.Items[0].ID
	// Una lista de un establecimiento no da precio sin él; la pantalla de producto consulta la predeterminada, que es de todos.
	general := b.crear(t, "/precios/listas", obj{"nombre": marca + " Todos", "vigenteDesde": hoy})
	b.api(t, http.MethodPut, "/precios/listas/"+general+"/items", obj{
		"items": []obj{{"productoId": prod.ID, "productoUnidadId": uni, "valor": "20"}},
	}, http.StatusOK, nil)
	ahora := time.Now().UTC().Truncate(time.Second)
	desde, hasta := ahora.Add(-time.Minute).Format(time.RFC3339), ahora.Add(time.Hour).Format(time.RFC3339)
	promo := b.crear(t, "/precios/promociones", obj{
		"nombre": marca, "tipo": "PRODUCTO", "regla": obj{"productoIds": []string{prod.ID}},
		"beneficio": obj{"tipo": "PORCENTAJE", "valor": "5"}, "vigenteDesde": desde, "vigenteHasta": hasta,
		"todosEstablecimientos": false, "establecimientoIds": []string{est},
	})
	dni := fmt.Sprintf("%08d", rand.IntN(1e8)) //nolint:gosec // G404: dato de prueba
	cli := b.crear(t, "/clientes/clientes", obj{
		"tipoDocumento": "1", "numeroDocumento": dni, "nombre": marca, "direccion": "Jr. E2E 2",
		"ubigeo": "150101", "correos": []string{"cliente@e2e.test"}, "telefono": "999999999",
	})
	inv := moverInventario(t, b, est, prod.ID, uni, marca)
	defer inv.vaciar()
	var emp obj
	b.leer(t, `{ empresaActual { id ruc razonSocial __typename }
		modulos { inventario caja compras promociones facturacionElectronica __typename }
		misEstablecimientos { id nombre codigo esPuntoVenta esAlmacen __typename } }`, nil, &emp)
	// Datos de referencia y la política de B: se comparan con la misma lectura sin persistir.
	var ref struct{ AfectacionesIgv, UnidadesSunat, PoliticaDescuento, TiposDocumentoIdentidad []obj }
	b.leer(t, `{ afectacionesIgv { codigo descripcion gratuita __typename } unidadesSunat { codigo descripcion __typename }
		politicaDescuento { rol topePorcentaje __typename }
		tiposDocumentoIdentidad { codigo abreviatura descripcion longitudMin longitudMax soloDigitos __typename } }`, nil, &ref)
	if len(ref.AfectacionesIgv) == 0 || len(ref.UnidadesSunat) == 0 || len(ref.PoliticaDescuento) == 0 ||
		len(ref.TiposDocumentoIdentidad) == 0 {
		t.Fatalf("faltan datos de referencia: %+v", ref)
	}

	// Lo que debe llegar a la pantalla, completo. Los decimales llegan sin ceros finales: la pantalla les da formato.
	dato := func(tipo string, campos obj) obj { campos["__typename"] = tipo; return campos }
	precio := dato("PrecioVigente", obj{"valorUnitario": "10", "precioConImpuesto": "11.8"})
	promocion := dato("Promocion", obj{"id": promo, "nombre": marca})
	regla := obj{"productoIds": []string{prod.ID}}
	promocionConRegla := dato("Promocion", obj{"id": promo, "nombre": marca, "tipo": "PRODUCTO", "regla": regla})
	ref1 := func(tipo, id string) obj { return dato(tipo, obj{"id": id, "nombre": marca}) }
	maestro := func(tipo, id string, extra obj) obj {
		m := dato(tipo, obj{"id": id, "nombre": marca, "activo": true, "version": 1})
		maps.Copy(m, extra)
		return obj{"maestros": dato(tipo+"Pagina", obj{"total": 1, "items": []obj{m}})}
	}
	documento := dato("TipoDocumentoIdentidad", obj{"codigo": "1", "abreviatura": "DNI"})
	establecimientos := []obj{dato("Establecimiento", obj{"id": est, "nombre": "Tienda " + marca, "activo": true})}
	casos := map[string]struct{ vars, data obj }{
		"Shell_Contexto": {nil, emp},
		"Catalogo_Listado": {obj{"buscar": marca, "establecimientoId": est, "almacenId": est, "conStock": true}, obj{
			"productos": dato("ProductoPagina", obj{"total": 1, "pagina": 0, "tamano": 20, "items": []obj{dato("Producto", obj{
				"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca, "activo": true, "codigoProductoSunat": nil,
				"categoria":     dato("Categoria", obj{"id": cat, "nombre": marca}),
				"afectacionIgv": dato("AfectacionIgv", obj{"codigo": "10", "descripcion": "Gravado - Operación Onerosa"}),
				"unidadBase": dato("ProductoUnidad", obj{
					"id": uni, "precio": dato("PrecioVigente", obj{"valorUnitario": "10", "precioConImpuesto": "11.8",
						"lista": dato("ListaPrecios", obj{"id": lista, "incluyeImpuesto": false})}),
					"unidadMedida": dato("UnidadMedida", obj{"id": und, "nombre": marca, "abreviatura": "O" + sufijo, "codigoSunat": "BX"}),
				}),
				"promocionVigente": promocion, "existencias": dato("Existencias", obj{"disponibleBase": "5"}),
			})}}),
			"categorias": dato("CategoriaPagina", obj{"items": []obj{dato("Categoria", obj{"id": cat, "nombre": marca})}}),
		}},
		"NuevaVenta_BuscarProductos": {obj{"buscar": marca, "establecimientoId": est}, obj{
			"productos": dato("ProductoPagina", obj{"total": 1, "items": []obj{dato("Producto", obj{
				"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca,
				"unidades": []obj{dato("ProductoUnidad", obj{
					"id": uni, "factor": "1", "esBase": true, "precio": precio,
					"unidadMedida": dato("UnidadMedida", obj{"id": und, "nombre": marca, "abreviatura": "O" + sufijo}),
				})},
				"promocionVigente": promocion,
			})}}),
		}},
		"Clientes_Listado": {obj{"buscar": dni}, obj{
			"clientes": dato("ClientePagina", obj{"total": 1, "pagina": 0, "tamano": 20, "items": []obj{dato("Cliente", obj{
				"id": cli, "tipoDocumento": documento, "numeroDocumento": dni, "nombre": marca, "condicionSunat": "NO_APLICA",
				"esClientesVarios": false, "activo": true,
				"credito": dato("Credito", obj{"linea": "0", "usado": "0", "bloqueado": true, "motivoBloqueo": "SIN_LINEA"}),
			})}}),
		}},
		"Clientes_Detalle": {obj{"id": cli}, obj{
			"cliente": dato("Cliente", obj{
				"id": cli, "tipoDocumento": documento, "numeroDocumento": dni, "nombre": marca, "nombreComercial": nil,
				"direccion": "Jr. E2E 2", "ubigeo": "150101", "correos": []string{"cliente@e2e.test"}, "telefono": "999999999",
				"esClientesVarios": false, "condicionSunat": "NO_APLICA", "estadoContribuyente": nil, "condicionConsultadaEn": nil,
				"credito": dato("Credito", obj{"linea": "0", "usado": "0", "disponible": "0", "bloqueado": true,
					"bloqueoManual": false, "motivoBloqueo": "SIN_LINEA"}),
				"activo": true, "version": 1,
			}),
		}},
		"Clientes_TiposDocumento": {nil, obj{"tiposDocumentoIdentidad": ref.TiposDocumentoIdentidad}},
		"Precios_Listas": {nil, obj{
			"listasPrecios": []obj{dato("ListaPrecios", obj{
				"id": lista, "nombre": marca, "moneda": "PEN", "incluyeImpuesto": false, "predeterminada": false,
				"derivarPorFactor": false, "redondeoDerivado": "TRUNCAR_2",
				"vigenteDesde": hoy, "vigenteHasta": nil, "establecimientoIds": []string{est}, "activo": true, "version": 1,
			})},
			"establecimientos": establecimientos,
		}},
		"Precios_Items": {obj{"listaId": lista}, obj{
			"listasPrecios": []obj{dato("ListaPrecios", obj{"id": lista, "nombre": marca, "incluyeImpuesto": false, "activo": true})},
			"itemsLista": dato("ItemListaPagina", obj{"total": 1, "items": []obj{dato("ItemLista", obj{
				"id": item, "valor": "10", "valorUnitario": "10", "precioConImpuesto": "11.8",
				"producto":       dato("Producto", obj{"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca}),
				"productoUnidad": dato("ProductoUnidad", obj{"id": uni, "unidadMedida": ref1("UnidadMedida", und)}),
			})}}),
			"categorias": dato("CategoriaPagina", obj{"items": []obj{ref1("Categoria", cat)}}),
		}},
		"Precios_Politica":        {nil, obj{"politicaDescuento": ref.PoliticaDescuento}},
		"Catalogo_Categorias":     {obj{"buscar": marca}, maestro("Categoria", cat, nil)},
		"Catalogo_Marcas":         {obj{"buscar": marca}, maestro("Marca", mar, nil)},
		"Catalogo_Presentaciones": {obj{"buscar": marca}, maestro("Presentacion", pre, nil)},
		"Catalogo_Unidades": {obj{"buscar": marca}, maestro("UnidadMedida", und,
			obj{"abreviatura": "O" + sufijo, "codigoSunat": "BX", "factorSugerido": nil})},
		"Catalogo_UnidadesSunat": {nil, obj{"unidadesSunat": ref.UnidadesSunat}},
		"Producto_Detalle": {obj{"id": prod.ID}, obj{
			"producto": dato("Producto", obj{
				"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca, "descripcion": nil,
				"categoria": ref1("Categoria", cat), "marca": ref1("Marca", mar), "presentacion": ref1("Presentacion", pre),
				"afectacionIgv": dato("AfectacionIgv", obj{"codigo": "10"}), "codigoTasa": nil, "icbper": false, "isc": nil,
				"codigoProductoSunat": nil, "controlaLotes": true, "stockMinimo": nil, "ubicacion": nil,
				"activo": true, "version": 1,
				"unidades": []obj{dato("ProductoUnidad", obj{
					"id": uni, "factor": "1", "esBase": true, "codigoBarras": nil, "unidadMedida": ref1("UnidadMedida", und),
				})},
			}),
		}},
		"Producto_Opciones": {nil, obj{
			"afectacionesIgv": ref.AfectacionesIgv,
			"tasasImpuesto":   []obj{}, // la prueba no crea ninguna
			"listasPrecios":   []obj{dato("ListaPrecios", obj{"id": lista, "nombre": marca, "incluyeImpuesto": false, "predeterminada": false})},
		}},
		"Producto_Precios": {obj{"id": prod.ID, "listaId": general}, obj{
			"producto": dato("Producto", obj{"id": prod.ID, "unidades": []obj{dato("ProductoUnidad", obj{
				"id": uni, "precio": dato("PrecioVigente", obj{"valorUnitario": "20", "precioConImpuesto": "23.6", "derivado": false}),
			})}}),
		}},
		"Productos_Buscar": {obj{"buscar": marca}, obj{
			"productos": dato("ProductoPagina", obj{"items": []obj{
				dato("Producto", obj{"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca}),
			}}),
		}},
		"Productos_Elegido": {obj{"id": prod.ID, "establecimientoId": est}, obj{
			"producto": dato("Producto", obj{
				"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca,
				"unidades": []obj{dato("ProductoUnidad", obj{
					"id": uni, "factor": "1", "esBase": true, "unidadMedida": ref1("UnidadMedida", und),
				})},
				"promocionVigente": promocionConRegla,
			}),
		}},
		"Promociones_Simular": {
			obj{"datos": obj{"productoId": prod.ID, "productoUnidadId": uni, "cantidad": "2", "establecimientoId": est}},
			obj{"simular": dato("Simulacion", obj{
				"incluyeImpuesto": false, "precioLista": "10", "cantidad": "2", "promocion": promocionConRegla, "descuento": "1",
				"subtotal": "19", "isc": "0", "tasaIgv": "18", "igv": "3.42", "icbper": "0", "total": "22.42",
			})},
		},
		"Promociones_Listado": {obj{"estado": "ACTIVA"}, obj{
			"promociones": []obj{dato("Promocion", obj{
				"id": promo, "nombre": marca, "tipo": "PRODUCTO", "aplicaA": "Papel " + marca,
				"beneficio": dato("Beneficio", obj{"tipo": "PORCENTAJE", "valor": "5"}),
				"regla":     regla, "todosEstablecimientos": false, "establecimientoIds": []string{est},
				"vigenteDesde": desde, "vigenteHasta": hasta, "estado": "ACTIVA", "version": 1,
			})},
			"establecimientos": establecimientos,
		}},
		"Inventario_Contexto": {nil, obj{"estadoInventario": "ACTIVO", "establecimientos": establecimientos}},
		"Inventario_Listado": {obj{"establecimientoId": est, "buscar": marca}, obj{
			"inventario": dato("ExistenciasPagina", obj{"total": 1, "items": []obj{dato("Existencias", obj{
				"producto":       dato("Producto", obj{"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca}),
				"disponibleBase": "5", "reservadoBase": "0", "minimo": nil, "estado": "OK",
			})}}),
			"conteosPorEstado": inv.conteos,
			"categorias":       dato("CategoriaPagina", obj{"items": []obj{ref1("Categoria", cat)}}),
			"marcas":           dato("MarcaPagina", obj{"items": []obj{ref1("Marca", mar)}}),
		}},
		"Inventario_Hoy": {obj{"establecimientoId": est}, obj{
			"movimientosHoy": dato("DocumentoMovimientoPagina", obj{"total": 2, "items": []obj{
				dato("DocumentoMovimiento", obj{
					"id": inv.traslado.ID, "tipo": "TRANSFERENCIA", "motivoCodigo": nil, "referencia": nil, "creadoEn": inv.traslado.CreadoEn,
					"establecimiento":        inv.origen,
					"establecimientoDestino": inv.destino,
					"movimientos": []obj{
						inv.movimiento(0, obj{"establecimiento": dato("Establecimiento", obj{"id": est})}),
						inv.movimiento(1, obj{"establecimiento": dato("Establecimiento", obj{"id": inv.destino["id"]})}),
					},
				}),
				dato("DocumentoMovimiento", obj{
					"id": inv.ingreso.ID, "tipo": "INGRESO_LIBRE", "motivoCodigo": "STOCK_INICIAL", "referencia": nil, "creadoEn": inv.ingreso.CreadoEn,
					"establecimiento":        inv.origen,
					"establecimientoDestino": nil,
					"movimientos":            []obj{inv.movimiento(2, obj{"establecimiento": dato("Establecimiento", obj{"id": est})})},
				}),
			}}),
		}},
		"Inventario_Kardex": {obj{"establecimientoId": est, "productoId": prod.ID, "tipo": []string{"INGRESO_LIBRE"}, "desde": hoy, "hasta": hoy}, obj{
			"movimientos": dato("MovimientoPagina", obj{"total": 1, "items": []obj{dato("Movimiento", obj{
				"id": inv.movimientos[2].ID, "tipo": "INGRESO_LIBRE", "registradoEn": inv.movimientos[2].RegistradoEn,
				"producto":     dato("Producto", obj{"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca}),
				"lote":         dato("LoteMovimiento", obj{"id": inv.lote, "codigo": marca}),
				"cantidadBase": "7", "saldoBase": "7", "costoUnitario": "2",
				"documento": dato("DocumentoMovimiento", obj{"id": inv.ingreso.ID, "motivoCodigo": "STOCK_INICIAL", "motivo": "e2e", "referencia": nil}),
			})}}),
		}},
		"Inventario_Lotes": {obj{"establecimientoId": est, "productoId": prod.ID, "activo": true}, obj{
			"lotes": dato("LotePagina", obj{"total": 1, "items": []obj{dato("Lote", obj{
				"id": inv.lote, "codigo": marca, "producto": dato("Producto", obj{"id": prod.ID, "codigo": marca, "nombre": "Papel " + marca}),
				"fechaIngreso": hoy, "fechaVencimiento": inv.vence, "situacion": "VIGENTE", "fisicoBase": "5", "reservadoBase": "0",
				"orden": inv.orden, "activo": true, "version": inv.version,
			})}}),
		}},
		"Inventario_Producto": {obj{"establecimientoId": est, "productoId": prod.ID}, obj{
			"producto": dato("Producto", obj{"id": prod.ID, "controlaLotes": true,
				"unidades": []obj{dato("ProductoUnidad", obj{"id": uni, "factor": "1", "esBase": true,
					"unidadMedida": dato("UnidadMedida", obj{"id": und, "nombre": marca, "abreviatura": "O" + sufijo})})},
				"existencias": dato("Existencias", obj{"fisicoBase": "5", "disponibleBase": "5"}),
			}),
			"activos": dato("LotePagina", obj{"items": []obj{dato("Lote", obj{
				"id": inv.lote, "codigo": marca, "fechaVencimiento": inv.vence, "situacion": "VIGENTE", "activo": true,
				"fisicoBase": "5", "reservadoBase": "0",
			})}}),
			"inactivos": dato("LotePagina", obj{"items": []obj{}}),
		}},
		"Inventario_Transferencias": {obj{"establecimientoId": est, "desde": hoy, "hasta": hoy}, obj{
			"transferencias": dato("TransferenciaPagina", obj{"total": 1, "items": []obj{dato("Transferencia", obj{
				"id": inv.traslado.ID, "creadoEn": inv.traslado.CreadoEn, "origen": inv.origen, "destino": inv.destino, "motivo": "e2e", "guia": nil,
				"movimientos": []obj{inv.movimiento(0, nil), inv.movimiento(1, nil)},
			})}}),
		}},
		// Con el inventario ACTIVO no hay conteo; con él, lo recorre la e2e del SPA.
		"Inventario_Conteo": {nil, obj{"conteoInicial": nil}},
		// Suscripción: su caso va aparte, por WebSocket.
		"Inventario_Stock": {},
	}

	// sv-edge publica el puerto; sv-internal llega a Keycloak y a los subgrafos.
	const nombre = "sv-graphql-router-ops"
	routerProduccion(t, nombre, "--network", "sv-edge", "--network", "sv-internal", "-p", "127.0.0.1::8080")
	p := sesion{base: "http://" + docker(t, 10*time.Second, nil, "port", nombre, "8080/tcp"), c: &http.Client{Timeout: 20 * time.Second}, tok: b.tok}
	porHash := func(t *testing.T, hash string, vars obj) (int, []byte) {
		return p.enviar(t, http.MethodPost, "/graphql", nil,
			obj{"variables": vars, "extensions": obj{"persistedQuery": obj{"version": 1, "sha256Hash": hash}}})
	}

	b2, err := os.ReadFile("../../operaciones.lock")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Actual struct{ Operaciones map[string]string }
	}
	if err := json.Unmarshal(b2, &lock); err != nil {
		t.Fatal(err)
	}
	// Las listas sin filtro traen también lo que haya en B.
	creados := map[string]bool{prod.ID: true, uni: true, cat: true, und: true, mar: true, pre: true, est: true, lista: true,
		item: true, promo: true, cli: true, inv.lote: true, inv.ingreso.ID: true, inv.traslado.ID: true}
	for _, m := range inv.movimientos {
		creados[m.ID] = true
	}
	for op, hash := range lock.Actual.Operaciones {
		t.Run(op, func(t *testing.T) {
			c, ok := casos[op]
			if !ok {
				t.Fatal("falta su caso de contrato")
			}
			if op == "Inventario_Stock" {
				probarStock(t, b, hash, inv)
				return
			}
			e, r := porHash(t, hash, c.vars)
			var g struct{ Data, Errors any }
			if err := json.Unmarshal(r, &g); err != nil || e != http.StatusOK || g.Errors != nil {
				t.Fatalf("%d %s", e, r)
			}
			var quiere any
			texto, _ := json.Marshal(c.data)
			_ = json.Unmarshal(texto, &quiere)
			if tiene := soloCreados(g.Data, creados); !reflect.DeepEqual(tiene, quiere) {
				texto2, _ := json.Marshal(tiene)
				t.Errorf("respuesta:\n%s\nse esperaba:\n%s", texto2, texto)
			}
		})
	}
	for op := range casos {
		if lock.Actual.Operaciones[op] == "" {
			t.Errorf("%s: hay caso, pero no está en operaciones.lock", op)
		}
	}

	// Con Inventario apagado, el Catálogo no pide el stock (R640).
	if e, r := porHash(t, lock.Actual.Operaciones["Catalogo_Listado"], obj{"buscar": marca}); e != http.StatusOK ||
		strings.Contains(string(r), "errors") || strings.Contains(string(r), "existencias") {
		t.Errorf("Catálogo sin stock = %d %s", e, r)
	}

	// Solo pasa lo del manifiesto.
	if e, r := p.enviar(t, http.MethodPost, "/graphql", nil, obj{"query": "query Shell_EmpresaActual { empresaActual { id } }"}); e != http.StatusForbidden {
		t.Errorf("no persistida = %d %s, se esperaba 403", e, r)
	}
	if e, r := porHash(t, strings.Repeat("0", 64), nil); e != http.StatusOK || !strings.Contains(string(r), "PERSISTED_QUERY_NOT_FOUND") {
		t.Errorf("hash desconocido = %d %s", e, r)
	}
}

// encenderPromociones: sin el módulo, promocionVigente es siempre null. No se apaga al terminar.
func encenderPromociones(t *testing.T, s sesion) {
	t.Helper()
	var r struct{ Modulos obj }
	s.leer(t, "{ modulos { inventario caja compras promociones facturacionElectronica version } }", nil, &r)
	version := r.Modulos["version"]
	delete(r.Modulos, "version")
	if r.Modulos["promociones"] != true {
		r.Modulos["promociones"] = true
		e, b := s.enviar(t, http.MethodPut, "/api/organizacion/modulos", map[string]string{"If-Match": fmt.Sprintf(`"%v"`, version)}, r.Modulos)
		if e != http.StatusOK {
			t.Fatalf("PUT /modulos = %d %s", e, b)
		}
	}
	esperar(t, "el módulo PROMOCIONES de B en la réplica de precios", 20*time.Second, func() bool {
		return existe(t, "precios", "SELECT coalesce((SELECT promociones_on FROM r_tenant), false)")
	})
}

// soloCreados quita de las listas los objetos con un id que la prueba no creó.
func soloCreados(v any, creados map[string]bool) any {
	switch v := v.(type) {
	case obj:
		for k, x := range v {
			v[k] = soloCreados(x, creados)
		}
	case []any:
		out := []any{}
		for _, x := range v {
			if o, ok := x.(obj); ok {
				if id, _ := o["id"].(string); id != "" && !creados[id] {
					continue
				}
			}
			out = append(out, soloCreados(x, creados))
		}
		return out
	}
	return v
}
