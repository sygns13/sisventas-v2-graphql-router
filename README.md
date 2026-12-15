# sisventas-v2 — graphql-router

Router GraphQL federado de solo lectura (Cosmo Router, ADR-008): compone los subgrafos de los servicios en un supergrafo, autentica (JWT de Keycloak), limita (*allow-list*, profundidad, costo) y sirve suscripciones aisladas por tenant.

- Spec: `.specs/13-graphql-lectura/` (workspace `SistemaVentas2020`).
- Estructura de repos: ADR-018.
- Licencia: propietaria, todos los derechos reservados (ver `LICENSE`).

## Estado

- T1 (spike): `spike/` y `docs/cosmo.md`. No es código de producción.
- T3 en adelante: configuración del router, imagen y compose.
