# sisventas-v2 — graphql-router

Router GraphQL federado de solo lectura (Cosmo Router, ADR-008): compone los subgrafos de los servicios en un supergrafo, autentica (JWT de Keycloak), limita (*allow-list*, profundidad, costo) y sirve suscripciones aisladas por tenant.

- Spec: `.specs/13-graphql-lectura/` (workspace `SistemaVentas2020`).
- Estructura de repos: ADR-018.
- Licencia: propietaria, todos los derechos reservados (ver `LICENSE`).

## Uso

```
cd ../plataforma && task up:graphql-router   # stack, subgrafos y router
task test                                    # unitarias y kit de seguridad (sin Docker)
task e2e                                     # contra el stack
```

`POST https://app.sisventas.localhost/graphql` (token de Keycloak) y `wss://app.sisventas.localhost/graphql/ws` (token en `connection_init`). Comandos, variables y estructura: `CLAUDE.md`.

La imagen arranca **cerrada** (producción): solo operaciones persistidas y sin introspección. Local y *staging* se abren por variables.

## Estado

- T1 (spike): `spike/` y `docs/cosmo.md`. No es código de producción.
- T3: router, autenticación, límites y observabilidad.
- T4: suscripciones por NATS, aisladas por tenant.
- T5: operaciones persistidas de `frontend`, fijadas en `operaciones.lock`.
- T6: rendimiento medido (`docs/rendimiento.md`), e2e de la pantalla compuesta con suscripción y `RUNBOOK.md`.
