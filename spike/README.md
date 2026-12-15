# Spike `13-graphql-lectura` T1 — Cosmo Router

Verifica las capacidades de Cosmo Router 0.386.0 que necesita `13`. Resultados: [`../docs/cosmo.md`](../docs/cosmo.md). **No es código de producción.**

## Piezas

| Carpeta | Qué es |
|---|---|
| `router/` | Router propio: Cosmo `router@0.386.0` (pseudo-versión del commit) + módulo `svtenant` (tenant del token en el subject EDFS, cierre al expirar el token, deadline global). Pruebas unitarias en `svtenant/` |
| `subgrafos/productos-go/` | Subgrafo Go (gqlgen, federación v2): `productos`, `producto`, `yo` (eco del token), `fallaInterna`, `lento`; `Producto @key(id)` |
| `subgrafos/existencias-rs/` | Subgrafo Rust (async-graphql): extiende `Producto.existencias` (DataLoader) y es dueño de `VentaResultado @key(id)`. `GET /conteo` = peticiones y lotes. `--sdl` imprime el SDL |
| `grafo/` | SDL de los subgrafos + `eventos.graphql` (EDFS) + `graph.yaml`; `supergrafo.json` lo genera `wgc` |
| `config/` | `config.yaml` (base) y overrides que se fusionan: `prod`, `global`, `passthrough`, `sinexpiracion` |
| `ops/operaciones/` | Operación persistida de ejemplo (`<sha256>.json`) |
| `pruebas/tokens.js` | k6: tokens reales de Keycloak (reusa `identidad/pruebas/lib.js`) → `tmp/tokens.json` (fuera de git; se borra al final) |
| `verificador/` | Pruebas Go (`FASE=base|prod|global|passthrough|sinexpiracion`) y `cmd/emisor` (emisor de tokens de prueba: expiración en segundos, otra audiencia, clave ajena) |
| `scripts/composicion.sh` | (b) `wgc router compose` + `graphql-inspector diff` (compatible, incompatible, inválida, deprecada) |
| `scripts/verificar.ps1` | Orquesta todo y escribe `evidencia/` |
| `evidencia/` | Salida de la última corrida (sin tokens: el script falla si encuentra un JWT) |

## Correr

Requisitos: en `../../plataforma`, `task up:identidad` y `task identidad:k6 -- semilla.js`; Docker; mkcert.

```powershell
powershell -ExecutionPolicy Bypass -File scripts\verificar.ps1            # construye, corre las 6 fases y baja todo
powershell -ExecutionPolicy Bypass -File scripts\verificar.ps1 -SinConstruir -Mantener
```

- Proyecto compose **`sv-graphql-spike`** (`-p` explícito). Nunca pasar `plataforma/.env` como `--env-file`: define `COMPOSE_PROJECT_NAME=sisventas-v2` y mezcla este compose con el de plataforma.
- La red `spike` es `internal: true`. El router se une además a `sv-internal`, solo para el JWKS de Keycloak.
- Pruebas unitarias del módulo: `docker run --rm -v "${PWD}\router:/src" -w /src golang:1.26.12-alpine3.25 go test ./svtenant/`.
