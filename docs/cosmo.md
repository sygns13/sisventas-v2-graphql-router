# Spike `13-graphql-lectura` T1: Cosmo Router

> Fecha: 2026-12-15 · Rama `tarea/13-graphql-lectura-T1` · Estado: **aprobado** por el usuario (2026-12-15, R168)
> Código y demostraciones: [`spike/`](../spike/README.md) · Evidencia: [`spike/evidencia/`](../spike/evidencia/)
> Spike: nada de esto es código de producción. T3 reescribe la configuración y el módulo con pruebas propias.

## 1. Versiones verificadas

| Pieza | Versión | Fuente |
|---|---|---|
| Cosmo Router | `router@0.386.0` (2026-12-14), Apache 2.0 | releases de `wundergraph/cosmo`; esquema de config `router/pkg/config/config.schema.json` del tag |
| Módulo Go del router | `github.com/wundergraph/cosmo/router v0.0.0-20261214160911-043eb0729efd` (commit del tag) | El repo **no publica tags Go** `router/vX.Y.Z`: se fija la pseudo-versión del commit |
| `wgc` (composición) | `0.136.6` (composition `0.69.1`) | npm |
| `@graphql-inspector/cli` | `8.0.1` | npm |
| Subgrafo Go | `gqlgen v0.17.98`, federación v2.5 | — |
| Subgrafo Rust | `async-graphql 7.2.1` + `async-graphql-axum 7.2.1` (la 8.x está en RC) | crates.io |
| IdP | Keycloak 26.8.2 real de `identidad` (tokens de `vend-a`, `admin-b`, `plataforma`) | R161 |
| NATS | `nats:2.15.3-alpine` efímero, solo core NATS | R162 |

## 2. Resultado por punto

Todas las demostraciones corren con `spike/scripts/verificar.ps1`: seis fases (configuraciones del router) y **0 fallos**.

| # | Capacidad | Resultado | Evidencia |
|---|---|---|---|
| a | Modo archivo, sin control plane | **Verificado.** `execution_config.file.path` + sin graph token. Sin llamadas a CDN, control plane ni graphqlmetrics (`graphql_metrics.enabled: false`). El router arranca y sirve en una red Docker `internal: true`, sin salida a Internet (GQL-NF5). | `TestA_ModoArchivo`, `resumen.txt` (`a-sin-red-externa OK`) |
| b | Composición offline y diff | **Verificado.** `wgc router compose -i graph.yaml -o supergrafo.json` funciona sin control plane: compone Go + Rust + EDFS y rechaza una composición inválida. `graphql-inspector diff` sobre `engineConfig.graphqlSchema`: un cambio aditivo pasa y una eliminación falla. Eliminar un campo ya `@deprecated` pasa con `--rule suppressRemovalOfDeprecatedField` (H-GQL-01). `wgc` consulta actualizaciones por red y trae telemetría: se apagan con `DISABLE_UPDATE_CHECK=true COSMO_TELEMETRY_DISABLED=true`. | `b-composicion.txt` |
| c | JWT/JWKS de Keycloak | **Verificado (HTTP).** `authentication.jwt.jwks[]` con `issuers`, `audiences: [sisventas-api]` y `algorithms: [RS256]`. Responde 401 sin token, con un token basura, con una clave fuera del JWKS, con otra audiencia y con un token expirado. Un token real de KC da 200. `Authorization` se propaga al subgrafo (eco del tenant). | `TestC_JWT_HTTP` |
| c | WS `connection_init` | **Verificado con desvío.** `websocket.authentication.from_initial_payload` valida `payload.Authorization`. Con un token inválido Cosmo **envía `connection_ack`**, luego un mensaje `error` `unauthorized` y **cierra con 1000, no con 4401** (H-GQL-02). La conexión no entrega datos. → P-GQL-04 | `TestC_WS_ConnectionInit` |
| c | Expiración y renovación en WS | **Requiere un módulo.** El router valida el token solo en `connection_init`: sin módulo, **sigue entregando eventos con el token vencido** (fase de control). Con el hook `OnReceiveEvents` del módulo `svtenant`, la suscripción se cierra en el primer evento posterior a `exp`. El router la cierra **sin avisar al cliente** (no envía `complete`). Renovación: graphql-transport-ws no permite cambiar el token en caliente; el mecanismo verificado es **reconectar con el token nuevo**. → P-GQL-08 | `TestC_WS_ExpiracionYRenovacion`, `TestC_WS_SinModuloSigueEntregando` |
| d | EDFS + NATS con tenant del token | **Verificado con un módulo.** La plantilla del subject **solo admite `{{ args.x }}`** (composition `EDFS_ARGS_REGEXP`): no hay acceso a claims. El módulo `svtenant` usa el hook **`SubscriptionOnCreate` (EXPERIMENTAL)**: reemplaza el segmento `_tenant_` de `ui._tenant_.ventas.resultado.{{ args.ventaId }}` por la única clave del claim `tenant`. Falla cerrado si el token no tiene tenant, si el tenant no es un UUID o si el argumento trae los comodines `*` o `>`. Dos tenants piden la misma venta y cada uno recibe solo lo suyo. Un evento en el subject literal de la plantilla no llega a nadie. El subgrafo dueño recibe el token del suscriptor al resolver la entidad (`tenantVisto`). **GQL-NF3: 2 × 100 suscriptores con consultas idénticas, 1 000 eventos, 0 entregas cruzadas. GQL-NF4: p95 1,2 ms** (local). | `TestD_*` |
| e | Operaciones persistidas | **Verificado con desvío.** `storage_providers.file_system` + `persisted_operations.storage` (`<path>/<object_prefix>/<sha256>.json` = `{"version":1,"body":…}`). Un hash conocido da 200; un hash desconocido, `PERSISTED_QUERY_NOT_FOUND`. `security.block_non_persisted_operations` bloquea el resto, pero responde **200 con `errors[]`** (por defecto, `legacy`) o **403** con `graphql_over_http.status_codes: September2026`. **Nunca 400** (H-GQL-03). La introspección apagada también responde 403. → P-GQL-05. También existe un manifiesto PQL (`persisted_operations.manifest`, hash → documento); no se probó. | `TestE_*` |
| f | Límites | **Verificado.** `complexity_limits.depth` 10 (11 → 400). `root_field_aliases` 30 (31 → 400). `cost_control` en `enforce` con `estimated_list_size: 20` (costo 810 > 500 → 400; el costo se expone en `X-WG-Cost-Estimated`). `max_request_body_size` responde 413, pero su **mínimo es 1 MB**: los 64 KB de H-GQL-03 no se pueden fijar en el router. → P-GQL-07. Timeouts: `traffic_shaping.all.request_timeout: 2s` corta a los 2,0 s y devuelve datos parciales, **pero solo con `retry.enabled: false`**: los reintentos vienen activos por defecto (5 intentos, backoff de 3 s) y estiraban el corte a 17 s. Sin timeout global nativo: el módulo (`RouterOnRequest`) pone un deadline por petición, que cortó a 1,0 s con un subgrafo de 10 s. | `TestF_Limites`, `TestG_Timeout…`, `TestGlobal_Deadline` |
| g | Enmascarado de errores | **Verificado con desvío.** `wrapped` + `omit_extensions: true` devuelve solo `Failed to fetch from Subgraph '<x>'`, sin internos y **sin `extensions.code`**. `wrapped` sin `omit_extensions` anida el error del subgrafo, mensaje incluido, en `extensions.errors`. `pass-through` + `allowed_extension_fields: [code]` conserva el `code` del subgrafo y elimina `stacktrace` y `sql`, pero **el mensaje del subgrafo pasa tal cual** (SQL incluido). El router no reescribe mensajes. → P-GQL-06 | `TestG_EnmascaradoErrores`, `TestG_PassThrough` |
| — | Batching de entidades (GQL-R2) | **Verificado.** 20 productos → 1 petición `_entities` al subgrafo Rust y 1 lote de DataLoader de 20. | `TestG_BatchingEntidades` |

## 3. Decisión H-GQL-04: EDFS o suscripción por subgrafo

**Recomendación: EDFS con el módulo `svtenant`** (rama "módulo personalizado" de design §3). Motivos:
- el aislamiento y GQL-NF3/NF4 se verificaron con tokens reales;
- los subgrafos no necesitan WebSocket ni SSE propios;
- el subgrafo dueño igual recibe el token al resolver la entidad, así que puede autorizar como segunda barrera.

Costo:
- exige un **build propio del router** (imagen con el módulo, no la oficial);
- depende de `SubscriptionOnCreate`, que Cosmo marca **EXPERIMENTAL** (la firma puede cambiar).

Mitigación:
- versión del router fijada;
- pruebas del módulo y GQL-NF3 en la CI de `graphql-router`, que fallan si el hook cambia;
- la alternativa por subgrafo queda documentada como respaldo.

## 4. Configuración verificada (claves exactas, router 0.386.0)

Reemplaza el bloque ilustrativo de design §5. Archivo completo: [`spike/config/config.yaml`](../spike/config/config.yaml). Overrides por fusión: `CONFIG_PATH=a.yaml,b.yaml`. El router expande `${VAR}`.

```yaml
execution_config: { file: { path: /grafo/supergrafo.json, watch: false } }
graphql_metrics: { enabled: false }
authentication:
  jwt:
    jwks:
      - { url: http://keycloak:8080/realms/sisventas/protocol/openid-connect/certs,
          issuers: ["${SV_KC_ISSUER}"], audiences: [sisventas-api], algorithms: [RS256],
          refresh_interval: 1m, refresh_unknown_kid: { enabled: true } }
authorization: { require_authentication: true }
websocket:
  absinthe_protocol: { enabled: false }
  authentication:
    from_initial_payload: { enabled: true, key: Authorization, export_token: { enabled: true, header_key: Authorization } }
headers: { all: { request: [ { op: propagate, named: Authorization }, { op: propagate, named: traceparent } ] } }
security:
  complexity_limits: { depth: { enabled: true, limit: 10 }, root_field_aliases: { enabled: true, limit: 30 } }
  cost_control: { enabled: true, mode: enforce, max_estimated_limit: ${SV_GQL_COSTO_MAX}, estimated_list_size: 20 }
  block_non_persisted_operations: { enabled: true }        # producción
introspection: { enabled: false }                          # producción
graphql_over_http: { status_codes: September2026 }         # R164
storage_providers: { file_system: [ { id: ops, path: /ops } ] }
persisted_operations: { storage: { provider_id: ops, object_prefix: operaciones } }
traffic_shaping:
  router: { max_request_body_size: 1MB }                   # mínimo del router; 64 KB en Traefik (R166)
  all: { request_timeout: 2s, retry: { enabled: false } }
subgraph_error_propagation: { enabled: true, mode: pass-through, allowed_extension_fields: [code], omit_locations: true }  # R165
events: { providers: { nats: [ { id: default, url: nats://… } ] } }
modules: { svtenant: { cerrar_al_expirar: true, timeout_global: 5s } }
```

SDL del subgrafo de eventos (EDFS, sin servicio): [`spike/grafo/eventos.graphql`](../spike/grafo/eventos.graphql).

## 5. Otros hallazgos

1. **`COMPOSE_PROJECT_NAME` de `plataforma/.env`.** Pasar ese `.env` como `--env-file` a otro compose lo mete en el proyecto `sisventas-v2`. En el spike, el primer `up` recreó el `nats` de plataforma con la config del spike. Se restauró con `task up` en plataforma (healthy, streams verificados). Corrección aplicada: el spike usa `-p sv-graphql-spike`, no lee ese `.env` (toma solo las dos variables del admin del IdP al entorno) y su NATS se llama `nats-spike`. Regla para T3: el compose de `graphql-router` es parte de plataforma (`02` design §2, R138); nunca un `--env-file` con `COMPOSE_PROJECT_NAME`.
2. **Límite de alias.** Cosmo limita los alias **de campos raíz** (`root_field_aliases`), no todos los alias. `svtenant` cuenta los de toda la operación (`max_alias`; R535).
3. **Expiración sin aviso** (resuelto en T4, §8). El cierre por expiración no notifica al cliente. `14` (ADR-021) debe reconectar `graphql-ws` antes de `exp`, con `connectionParams` como función que lee el token vigente.
4. **Config de módulos.** El router decodifica la config de módulos con `mapstructure.Decode`, sin hook de duraciones: los tiempos se pasan como texto (`"5s"`) y se parsean en `Provision`.
5. **Imagen.** El build propio usa `golang:1.26` (el router exige go 1.26.0) y distroless. El subgrafo Rust necesita `distroless/cc` (glibc).

## 6. Decisiones del usuario e impacto en specs (aplicado 2026-12-15)

- P-GQL-04 → R163: se acepta cierre 1000 (no 4401). P-GQL-05 → R164: 403 (`September2026`). P-GQL-06 → R165: `pass-through` + enmascarado en cada subgrafo. P-GQL-07 → R166: 64 KB en Traefik, por el momento. P-GQL-08 → R167: build propio con `svtenant`.
- ADR-008: **Aceptada**, con los resultados, la decisión EDFS + módulo y la versión fijada.
- `13` requirements H-GQL-02/03/04/05, design §1/§2/§3/§5/§6/§7 y T3 actualizados.

## 7. Hallazgos de T3 (mismo Cosmo 0.386.0)

1. **`${VAR}` sin valor = vacío, sin aviso.** Un nombre mal escrito deja el valor por defecto de Cosmo, que es abierto. Por eso `internal/arranque` verifica la configuración efectiva antes de arrancar.
2. **Telemetría de uso.** El router envía datos a PostHog salvo `COSMO_TELEMETRY_DISABLED=true`; el binario la fuerza.
3. **WebSocket solo en `graphql_path`.** No hay ruta propia para WebSocket: Traefik reescribe `/graphql/ws` a `/graphql`.
4. **Mensajes WebSocket sin límite.** Cosmo los lee enteros antes de autenticar; `svtenant` corta la conexión pasados 64 KB (`max_mensaje_ws`).
5. **Errores sin `code`.** Si el subgrafo no responde, excede los 2 s o devuelve algo que no es GraphQL, Cosmo no pone `extensions.code`. `svtenant` (`OnOriginResponse`) devuelve `DOWNSTREAM_SERVICE_ERROR`. Con un 200 en JSON sin `data` ni `errors`, además, Cosmo muestra el nombre del subgrafo: `svtenant` lo trata igual.
6. **Hash persistido desconocido.** Responde 200 con `PERSISTED_QUERY_NOT_FOUND` (protocolo APQ), no 403; no ejecuta nada. Aceptado (P-GQL-10, R532).
7. **El costo no ve `tamano`.** Sin `@listSize` en el SDL, cada lista cuenta 20 elementos: pedir 20 o 100 cuesta lo mismo (P-GQL-11: se revisa con `07` a `12` en el supergrafo, R533). Medido: búsqueda de Nueva venta 2141; listas anidadas de 2 niveles 8821; de 3 niveles 176821. Máximo: 3000.
8. **Métricas sin operación.** Cosmo no etiqueta el nombre de la operación; se agrega con `telemetry.metrics.attributes`.
9. **WebSocket sin `connection_init`.** Se cierra a los 5 s con un mensaje de error. Cosmo pone en él el texto del error de red, con la IP del contenedor y la de Traefik; `svtenant` las quita (`limite_ws.go`).
10. **Peticiones comprimidas.** Cosmo descomprime gzip por defecto y mide el tamaño después; se apaga (`decompression_enabled: false`) para que los 64 KB de Traefik sean el tamaño real.
11. **Dependencias.** El `go.mod` de Cosmo 0.386.0 trae versiones con vulnerabilidades (`chi`, `x/net`, `gobwas/ws`, `otel`): se suben en el nuestro.
12. **Las operaciones por WebSocket no pasan por `Middleware`** ni tienen el deadline de `RouterOnRequest`: `svtenant` les aplica los alias y el plazo en `OnOriginRequest`, antes de cada llamada a un subgrafo.
13. **Consultas por GET.** Cosmo las admite y registra la URL (por defecto solo omite `variables`); `svtenant` responde 405 y `access_logs` omite los parámetros de GraphQL.

## 8. Hallazgos de T4: suscripciones (mismo Cosmo 0.386.0)

1. **Token vencido.** Cosmo no vuelve a mirar el token después de `connection_init`. `svtenant` lee `exp` de ese mensaje y cierra la conexión con 4403 al llegar la hora (`expiracion_ws.go`). `graphql-ws` reconecta con 4403, no con 4401 (R548). No cierra el socket directamente: Cosmo busca las conexiones por descriptor (epoll) y uno reutilizado se confundiría; despierta la lectura y Cosmo libera la conexión con sus suscripciones.
2. **Ráfagas al mismo *subject*: se perdían notificaciones (P-GQL-12); corregido con un *fork* (R550).** En Cosmo, `pkg/pubsub/nats/adapter.go` usa `make(chan *nats.Msg)` con `ChanSubscribe`: lo que llega mientras procesa un evento, `nats.go` lo descarta (*slow consumer*). Medido:

   | Publicación | Enviadas → entregadas |
   |---|---|
   | Directa, sin pausa | 2 → 1; 5 → 1; 20 → 1; 100 → 1 |
   | Con el *relay* real, una transacción | 3 → 1; 10 → 5; 30 → 14 |
   | Directa, copia de Cosmo con búfer de 1 024 | 2 → 2; 5 → 5; 20 → 20; 100 → 100 |

   Corrección: [`sygns13/sisventas-v2-cosmo`](https://github.com/sygns13/sisventas-v2-cosmo), rama `sv/0.386.0`, tag `router/v0.386.0-sv.1`, vía `replace` en `go.mod`. Trae solo `LICENSE` y `router/` de `043eb0729efd` (commit 1, mismo hash de árbol que el original) y el búfer de 1 024 (commit 2, una línea). `TestSuscripcionRafaga`: 100 de 100, en orden. Pasados 1 024 mensajes en espera, el resto se pierde (aceptado, R552).

   Cosmo ya lo conoce: issue [#3706](https://github.com/wundergraph/cosmo/issues/3706), con los PR #3710 y #3784 abiertos al 2026-12-29. Cuando una versión lo traiga, se quita el `replace`.
3. **NATS caído.** Con `skip_unavailable_providers: true` el router arranca y responde consultas; se conecta solo cuando NATS vuelve, y las suscripciones abiertas siguen. Suscribirse mientras NATS está caído da error al cliente. Lo publicado durante la caída no se recupera (core NATS).
4. **Conexión a NATS.** Cosmo solo se conecta si el supergrafo tiene suscripciones: con el real de hoy, `SV_NATS_*` no se usa todavía.
5. **Medidas** (2 tenants × 100 suscriptores, 1 000 eventos): 0 entregas cruzadas (GQL-NF3); p50 1.6 ms, p95 2.2 ms, máximo 5.4 ms (GQL-NF4). Punta a punta por Traefik, del *commit* al cliente: 7 a 22 ms.

## 9. Hallazgos de T5: operaciones persistidas (mismo Cosmo 0.386.0)

1. **Documento alterado.** Si `<sha256>.json` no contiene el documento de ese SHA-256, Cosmo responde 500 al pedirlo, sin decir la causa, ni en el log. `cmd/operaciones` y `TestOperacionesFijadas` lo detectan antes de construir la imagen.
2. **Entidades en una petición.** Si dos partes de la consulta piden entidades distintas al mismo subgrafo (precio de la unidad y promoción del producto), Cosmo las junta: `f1: _entities(representations: $representations_f1) @include(if: $includeF1)`. `Catalogo_Listado` y `NuevaVenta_BuscarProductos` hacen 1 petición a `catalogo` y 1 a `precios`, con 1 fila o con 20.
