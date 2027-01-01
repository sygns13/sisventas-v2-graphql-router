# Runbook — graphql-router

Operación del router GraphQL (13-graphql-lectura T6). Spec: `.specs/13-graphql-lectura/` (design §2 composición, §3 suscripciones,
§4 operaciones persistidas, §5 configuración). Comandos en PowerShell (Windows) o bash (Linux/CI), desde la raíz de este repo, salvo
que se diga otra cosa. URLs locales: `https://app.sisventas.localhost/graphql`, `wss://app.sisventas.localhost/graphql/ws`, Grafana
`https://grafana.sisventas.localhost`. Contenedor: `sisventas-v2-graphql-router-1` (distroless, sin shell).

- **Códigos de salida:** `task` devuelve 201 cuando falla un comando; `task -x …` devuelve el real.
- **El router no guarda nada:** reiniciarlo o volver a una versión anterior nunca pierde datos. Solo corta los WebSocket abiertos.
- **Supergrafo, operaciones y configuración van dentro de la imagen.** Cambiar un archivo no tiene efecto hasta construirla
  (`task up`) y, en producción, desplegarla.

## 1. Levantar el router desde cero

Requisitos: Docker, `task` (go-task), `mkcert`, `git`, PowerShell 5.1+ o pwsh, y Go 1.26 para las pruebas.

1. Repos hermanos en una misma carpeta: `plataforma`, `libs-go`, `identidad`, `graphql-router` y los de los fragmentos que incluye
   `../plataforma/compose.servicios.yaml`.
2. `task -d ../plataforma setup` (una vez). En Linux/CI basta `task -d ../plataforma env` y `task -d ../plataforma certs`.
3. En una máquina nueva, primero `task -d ../plataforma up` (crea las redes, R256). Luego `task -d ../plataforma up:graphql-router`:
   infra, identidad, los subgrafos y el router. Después de cambiar algo de este repo: `task up`.
4. Semilla sintética para la e2e (idempotente): `task -d ../identidad k6 -- semilla.js`.
5. Verificar: `docker ps` muestra `sisventas-v2-graphql-router-1 (healthy)` y `task e2e -- -run 'TestE2E_Flujo$'` pasa.

El router queda *healthy* aunque un subgrafo o NATS estén caídos: el resto sigue respondiendo.

| No arranca; el log dice | Causa / solución |
|---|---|
| `falta la variable SV_…` | Obligatorias: `SV_IDP_ISSUER`, `SV_IDP_JWKS_URL`, `SV_NATS_PASSWORD` |
| `la introspección debe estar apagada`, `solo se admiten operaciones persistidas` | `SV_ENV` no es `local`, `ci` ni `staging` y se abrió algo de desarrollo. En producción no se define `SV_GQL_*` con la imagen sola; con el compose de este repo, `SV_GQL_INTROSPECCION=false` y `SV_GQL_SOLO_PERSISTIDAS=true` |
| `require_authentication`, `dev_mode`, *playground* | Alguien cambió `config/config.yaml`: restaurarlo. Es una protección, no se salta |

## 2. Actualizar el supergrafo

Cuando un subgrafo cambia su SDL. **Orden: primero el subgrafo que ofrece el campo, después el router, al final el SPA que lo pide.**

1. En `contratos`: PR con el SDL (la CI compone y rechaza cambios incompatibles) y, ya en `master`, un tag `vX.Y.Z`, que publica el
   Release con `supergrafo.json`.
2. Aquí, en una rama:

   ```powershell
   task supergrafo:actualizar VERSION=vX.Y.Z    # comprueba el SHA-256; escribe grafo/supergrafo.json y supergrafo.lock
   task test                                    # incluye cada operación persistida contra el supergrafo nuevo
   task up; task e2e
   ```

3. PR. La e2e corre en la CI al llegar a `master`; para verla antes del *merge*: `gh workflow run ci.yml --ref <rama>`.

| Falla | Causa / solución |
|---|---|
| `SHA-256 …, la versión … publica …` | Descarga incompleta: repetir. Si sigue, el Release se alteró: no usarlo |
| `TestOperaciones`: no valida | El SPA usa un campo que la versión nueva ya no tiene. No desplegar: el campo vuelve a `contratos` como `@deprecated` |
| `TestOperaciones`: costo | La operación pasó de 3000 (`SV_GQL_COSTO_MAX`). Se corrige la operación en `frontend`; subir el máximo es una decisión (R526) |
| El campo nuevo da `El servicio no está disponible.` o llega `null` con error | El subgrafo desplegado es anterior al SDL: desplegar el subgrafo |

## 3. Actualizar las operaciones del SPA

Una operación nueva o cambiada en `frontend` no existe en producción hasta fijarla aquí. **Primero el router, después el SPA.**

```powershell
task operaciones:actualizar REF=<commit de master de frontend>   # 40 caracteres
task test; task up; task e2e -- -run TestE2E_Operaciones          # una operación nueva necesita su caso
```

Quedan dos manifiestos: el nuevo y el anterior, que usa el SPA desplegado. Si el router se actualizó varias veces sin desplegar el SPA,
decir cuál conservar: `DESPLEGADO=<commit del SPA desplegado>`.

**El SPA recibe `PERSISTED_QUERY_NOT_FOUND`** (200, sin datos): su manifiesto no está en la imagen. Recargar no lo arregla.

1. Commit del SPA desplegado: ¿aparece en `operaciones.lock`, en `actual` o en `anterior`?
2. No: `task operaciones:actualizar REF=<actual del lock> DESPLEGADO=<commit del SPA>` y desplegar el router. Más rápido, si hay una
   imagen anterior del router que lo traía: §4.

**403** en vez de eso: la petición no llevaba hash (un SPA de desarrollo, o alguien probando a mano). Es lo correcto en producción.

## 4. Volver a una versión anterior

**Lo más rápido es la imagen anterior:** trae su supergrafo, sus operaciones y su configuración. Cada `master` publica
`ghcr.io/sygns13/sisventas-v2-graphql-router:<SHA del commit>` **antes de que corra la e2e**: que la imagen exista no dice que la e2e
pasó. Elegir un commit con la CI completa en `success`.

```powershell
git log --first-parent --oneline -10 master                                  # candidatos
gh run list --workflow ci.yml --branch master --event push --commit <sha>    # success = pasó también la e2e
docker manifest inspect ghcr.io/sygns13/sisventas-v2-graphql-router:<sha>    # la imagen existe (SHA de 40 caracteres)
```

- **Producción:** poner ese tag en el compose y recrear solo el router (el compose de producción llega con `01-plataforma` T10).
- **Local:** `git switch --detach <commit>`, `task up` y, al terminar, `git switch -`.

Antes de volver, comprobar que esa versión sirve al SPA desplegado: su commit tiene que estar en `git show <sha>:operaciones.lock`. Si
no está, volver también el SPA, **antes** que el router.

**Dejarlo fijo en el repo** (si no, el próximo despliegue trae otra vez el problema), en una rama y con PR:

| Qué falló | Comando |
|---|---|
| El supergrafo | `task supergrafo:actualizar VERSION=<versión anterior>` (la de `git log -p supergrafo.lock`) |
| Las operaciones | `task operaciones:actualizar REF=<anterior> DESPLEGADO=<actual>`: conserva las dos, por si el SPA nuevo ya salió |
| La configuración, el módulo o Cosmo | `git revert <commit>` |

Después, `task test`. Si `TestOperaciones` falla al volver el supergrafo, hay operaciones que usan lo que se quita: volver también las
operaciones y el SPA. Con un supergrafo sin una suscripción, el SPA recibe un error al suscribirse y la pantalla deja de actualizarse sola.

## 5. Subgrafo lento o caído

**Qué ve el usuario:** la pantalla tarda 2 s y llega con una parte vacía. El router corta cada subgrafo a los 2 s, sin reintentos, y
toda la petición a los 5 s. Responde 200 con lo que sí llegó y `errors[]` con `El servicio no está disponible.`
(`DOWNSTREAM_SERVICE_ERROR`). Si el que falla es el que da la lista (`catalogo` en una búsqueda), no hay datos.

**1. Cuál es.** Grafana → Explore → Prometheus. El log del router (`subgrafo sin respuesta GraphQL`) trae el `trace_id` y el motivo, pero
no el nombre:

```promql
# Llamadas sin respuesta, por subgrafo. Vacío = ninguna
sum by (wg_subgraph_name) (increase(router_http_requests_error_total{wg_subgraph_name!=""}[10m]))
# p95 en ms, por subgrafo. Una parte pequeña de llamadas cortadas no lo mueve: mirar siempre la anterior
histogram_quantile(0.95, sum by (le, wg_subgraph_name) (rate(router_http_request_duration_milliseconds_bucket{wg_subgraph_name!=""}[5m])))
# p95 en ms, por operación, completa
histogram_quantile(0.95, sum by (le, graphql_operation_name) (rate(router_http_request_duration_milliseconds_bucket{wg_subgraph_name=""}[5m])))
```

Referencia sana, con 10 000 productos: `docs/rendimiento.md`.

**2. Por qué.** Grafana → Explore → Tempo → TraceQL, o pegar el `trace_id` del log:

```
{ resource.service.name="graphql-router" && name="Engine - Fetch" && duration > 500ms }
{ resource.service.name="graphql-router" && span.wg.subgraph.name="inventario" && status=error }
```

| En la traza | Causa | Qué hacer |
|---|---|---|
| Un solo `Engine - Fetch` largo y, dentro del subgrafo, un SQL largo | Consulta lenta | RUNBOOK de ese servicio, rendimiento |
| Dentro del subgrafo, `pool.acquire` largo | Sin conexiones libres: otra consulta las ocupa | Igual; buscar la consulta que las retiene |
| `context deadline exceeded` y nada del subgrafo | No contesta: caído, colgado o sin red | `docker ps` y `docker logs --since 10m sisventas-v2-<svc>-1`; `docker restart` si está colgado |
| Todos los `Engine - Fetch` largos | El problema es común: PostgreSQL o la máquina | `docker stats --no-stream` |
| Los `Engine - Fetch` cortos y el total largo | El router o el borde | `AuthRequest` largo = `authz`; `Operation - Plan` largo = operación nueva, solo la primera vez |
| Varios `Engine - Fetch` seguidos al mismo subgrafo | N+1 en una operación (GQL-R2) | `TestOperaciones` debía impedirlo: reportar con el `trace_id` |

Reiniciar el **router** no arregla un subgrafo lento. No subir el plazo de 2 s para tapar el problema.

## 6. Suscripciones

El aviso solo trae la clave; la pantalla vuelve a consultar. Si un aviso se pierde, el dato está bien y solo falta refrescar (R552).

**Una pantalla no se actualiza sola.** En orden:

1. ¿El router escucha? Con la pantalla abierta tiene que haber un `ui.<tenant>.…`. En local:
   `curl.exe -s "http://127.0.0.1:58222/connz?subs=1"` y buscar la conexión `cosmo.router.edfs.nats.default`. En Prometheus:
   `router_engine_subscriptions` (suscripciones) y `router_engine_connections` (WebSocket abiertos).
2. Si no está la conexión: NATS caído o contraseña de `graphql` distinta (`docker logs sisventas-v2-graphql-router-1`, buscar `NATS`).
   El router reconecta solo; lo publicado durante la caída no se recupera.
3. Si escucha y no llega nada: el servicio no publica. `sv_ui_notificaciones_total{resultado="error"}` y el outbox (RUNBOOK del servicio).
4. Si llega a unos sí y a otros no: el *subject* lleva el tenant del token. Comprobar que la sesión sea de esa empresa.

| Cierre del WebSocket | Significado |
|---|---|
| `4403` | Venció el token (R537). El SPA reconecta con uno nuevo; si se repite sin parar, no está renovando la sesión |
| `1000` tras un `error` | Token inválido en `connection_init` (R163) |
| 404 al abrir | Traefik solo deja pasar el handshake en `/graphql/ws`: un proxy intermedio quitó `Upgrade` o `Connection` |
| 429 | `sv-ratelimit`: 100/s por IP |

## 7. Respuestas de error

| Respuesta | Quién | Causa |
|---|---|---|
| 401 | Traefik (ForwardAuth) o el router | Token ausente, vencido o de otra audiencia. Si son **todos**, el JWKS: ¿Keycloak arriba?, ¿`SV_IDP_ISSUER` igual al `iss`? |
| 403 | Router | Operación no persistida o introspección en producción (§3) |
| 404, 405 | Traefik, router | `GET`: solo se admite `POST` |
| 413 | Traefik | Más de 64 KB |
| 400 | Router | Consulta inválida, profundidad > 10, costo > 3000 o más de 30 alias (`TOO_MANY_ALIASES`) |
| 500 al pedir un hash | Router | El archivo de la operación no coincide con su hash (`docs/cosmo.md` §9): `task test -- -run TestOperacionesFijadas ./test/integracion` |
| 200 con `FORBIDDEN` u otro `code` | El subgrafo | Lo decide el servicio, no el router: su RUNBOOK |

## 8. Subir la versión de Cosmo

`CLAUDE.md`, "Convenciones": el *fork*, qué pruebas correr y qué revisar. Volver atrás: §4.
