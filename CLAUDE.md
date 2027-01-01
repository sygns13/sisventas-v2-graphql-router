# CLAUDE.md — sisventas-v2/graphql-router

Guía para Claude Code en este repo. Spec: [`../../.specs/13-graphql-lectura/`](../../.specs/13-graphql-lectura/) (requirements, design, tasks). Router: ADR-008 (Cosmo). JWT en el borde: ADR-019. Estructura de repos: ADR-018 (`../../.specs/adr/`).

## Qué es

Router GraphQL federado de solo lectura (Cosmo Router, modo archivo, sin control plane). Sin BD ni lógica de negocio (GQL-R1): compone, autentica, limita y observa. Cada subgrafo autoriza y filtra por tenant.

## Comandos

- `task test` — unitarias y kit de seguridad (`test/integracion`: binario y `config.yaml` reales, IdP y subgrafos falsos). Las suscripciones levantan NATS con Docker (sin Docker se omiten; en la CI, no): aislamiento, GQL-NF3, GQL-NF4, caída de NATS. Una: `task test -- -run TestLimites ./test/integracion`.
- `task test:race`, `task lint` — en contenedor.
- `task up` — construye y levanta el router (los subgrafos ya arriba); todo junto: `task up:graphql-router` en `../plataforma`. `task logs`.
- `task e2e` — por Traefik con tokens de Keycloak; requiere `task up:graphql-router` y la semilla (`task k6 -- semilla.js` en `../identidad`). `TestE2E_Flujo` (borde, composición, tenant, 64 KB, WebSocket), `TestE2E_Produccion` (imagen por defecto en `sv-internal`, sin Internet: *allow-list*, GQL-NF1 y GQL-NF5), `TestE2E_BusquedaNuevaVenta` (GQL-NF2: carga de 30 s con 10 000 productos en la empresa B, que se borran al terminar), `TestE2E_StockActualizado` (movimiento en `inventario` → aviso por WebSocket en < 2 s → la búsqueda de Nueva venta con el stock nuevo; con `SV_E2E_SUPERGRAFO=<ruta>` prueba un supergrafo sin publicar), `TestE2E_VentaResultado` (outbox → relay → NATS → router → Traefik, con productor y subgrafo falsos), `TestE2E_TokenVencido` (4403 por Traefik), `TestE2E_PermisosNATS` y `TestE2E_Operaciones` (contrato de cada operación persistida, con la imagen de producción).
- `task supergrafo:prueba` — regenera `test/suscripciones/supergrafo.json` (requiere Node). Las suscripciones llegan al supergrafo real con el SDL de su subgrafo dueño (R544).
- `task supergrafo:actualizar VERSION=vX.Y.Z` — baja el Release de `contratos`, comprueba el SHA-256 y escribe `grafo/supergrafo.json` y `supergrafo.lock`. `task supergrafo:verificar`.
- `task operaciones:actualizar REF=<commit de frontend>` — baja `operaciones/operaciones.json` de ese commit, comprueba cada SHA-256 y escribe `ops/operaciones/` y `operaciones.lock`.
- Spike T1 (referencia): `powershell -ExecutionPolicy Bypass -File spike\scripts\verificar.ps1`; ver `spike/README.md`.

## Arquitectura

- `cmd/graphql-router` — Cosmo 0.386.0 como librería + `svtenant`. Subcomando `salud` para el healthcheck (distroless). `cmd/supergrafo` y `cmd/operaciones` — actualizan lo que viene de `contratos` y de `frontend`.
- `internal/arranque` — valores por defecto y `Verificar`: revisa la configuración **efectiva** y no arranca si falta autenticación, si hay `dev_mode` o *playground*, o si fuera de `local`/`ci`/`staging` hay introspección u operaciones no persistidas. Hace falta porque Cosmo reemplaza por vacío, sin avisar, un `${VAR}` sin valor. Apaga también la telemetría de Cosmo (PostHog).
- `internal/svtenant` — módulo de Cosmo: solo `POST` y el handshake WebSocket, deadline global y ≤ 30 alias en toda la operación (también por WebSocket), tenant del token en el *subject* de las suscripciones, cierre del WebSocket en `exp` con 4403 (`expiracion_ws.go`), mensajes WebSocket ≤ 64 KB y error con `code` cuando el subgrafo no responde GraphQL. Falla cerrado.
- `config/config.yaml`, `grafo/`, `ops/operaciones/` (persistidas, `<sha256>.json`) van **dentro de la imagen**.
- `test/e2e` — módulo Go aparte: `libs-go` cambiaría las dependencias con las que se verificó Cosmo.
- `docs/cosmo.md` — capacidades verificadas y hallazgos. `docs/rendimiento.md` — medidas de los GQL-NF. `RUNBOOK.md` — actualizar, revertir y diagnosticar.

| Variable | Por defecto (imagen) | Local |
|---|---|---|
| `SV_ENV` | `prod` | `local` |
| `SV_IDP_ISSUER`, `SV_IDP_JWKS_URL` | obligatorias | compose |
| `SV_NATS_URL`, `SV_NATS_USER` | `nats://nats:4222`, `graphql` | igual |
| `SV_NATS_PASSWORD` | obligatoria | compose |
| `SV_GQL_INTROSPECCION` | `false` | `true` |
| `SV_GQL_SOLO_PERSISTIDAS` | `true` | `false` |
| `SV_GQL_COSTO_MAX` | `3000` | `3000` |
| `SV_OTEL_HABILITADO`, `SV_OTEL_ENDPOINT` | `true`, `http://otel-collector:4317` | igual |

## Convenciones

- **Operación nueva o cambiada**: el `.graphql` va en `frontend`; aquí, `operaciones:actualizar` y su caso en `TestE2E_Operaciones` (sin caso, falla; una suscripción se prueba por WebSocket, como `Inventario_Stock`). `TestOperaciones` comprueba cada una sin Docker: válida contra el supergrafo, dentro de los límites y con las mismas peticiones a subgrafos con 1 fila que con 20 (GQL-R2).
- **`REF` es un commit de `master` de `frontend`** (o de una rama que se fusionará con *merge commit*: con *squash* desaparece). `operaciones.lock` conserva también el manifiesto anterior, que usa el SPA desplegado hasta que se despliega el nuevo: **primero el router, después el SPA**. Si el router se actualizó varias veces entre dos despliegues del SPA, `DESPLEGADO=<commit>` fija cuál conservar.
- **Cosmo sale de un *fork*** (`replace` en `go.mod` → `sygns13/sisventas-v2-cosmo`, tag `router/v0.386.0-sv.1`): una línea sobre 0.386.0 para no perder ráfagas de NATS (`docs/cosmo.md` §8, R550). Al subir de versión: si trae el arreglo (issue 3706), quitar el `replace`; si no, rehacer la rama `sv/<versión>` y su tag. `TestSuscripcionRafaga` avisa si falta.
- **Subir Cosmo** = correr `task test`, `task e2e` y revisar `docs/cosmo.md` §7 (`SubscriptionOnCreate` es EXPERIMENTAL).
- El límite de 64 KB en HTTP está en Traefik (`plataforma/traefik/dinamico/graphql.yml`); el router solo garantiza 1 MB. `/graphql/ws` se reescribe a `/graphql` y solo admite el handshake: va sin ForwardAuth.
- Suscripciones: el *subject* lleva el literal `_tenant_` (lo reemplaza `svtenant`) y la notificación solo `{__typename, claves}` (`eventos.md` §1.1).
- Compose propio: **nunca** `--env-file ../plataforma/.env` (trae `COMPOSE_PROJECT_NAME=sisventas-v2` y pisa servicios de plataforma).

## Reglas de oro

- No modificar nada fuera de `sisventas-v2/`. El legado (`Angular-Frontend`, `Java-Backend`, `bd`) es solo lectura.
- Sin secretos en git: `.env`, certificados y llaves están en `.gitignore`; `gitleaks detect` debe salir limpio. No copiar secretos del legado.
- E/S no bloqueante, deadlines y cancelación (ADR-007). Multiempresa: tenant del token + RLS (ADR-005).
- Si una decisión no está en la spec o en una ADR aceptada: detenerse y preguntar.
- Rama principal `master`. Una tarea de `tasks.md` = una rama `tarea/<spec>-<Tn>` = un PR. Commits convencionales. Sin merge sin revisión del usuario.
- Al terminar una tarea: marcar la casilla en `.specs/<spec>/tasks.md`, actualizar `trazabilidad.md`/`preguntas.md` si corresponde y este archivo si cambian comandos o convenciones.
