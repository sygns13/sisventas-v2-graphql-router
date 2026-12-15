# CLAUDE.md — sisventas-v2/graphql-router

Guía para Claude Code en este repo. Spec: [`../../.specs/13-graphql-lectura/`](../../.specs/13-graphql-lectura/) (requirements, design, tasks). Router: ADR-008 (Cosmo). JWT en el borde: ADR-019. Estructura de repos: ADR-018 (`../../.specs/adr/`).

## Qué es

Router GraphQL federado de solo lectura (Cosmo Router, modo archivo, sin control plane). Sin BD ni lógica de negocio (GQL-R1): compone, autentica, limita y observa. Cada subgrafo autoriza y filtra por tenant.

## Comandos

Por definir en T3. Spike T1: ver `spike/README.md`.

## Arquitectura

- `spike/` (T1): subgrafos de juguete (Go/gqlgen, Rust/async-graphql), compose efímero (router + subgrafos + NATS) y scripts de verificación. Queda como referencia.
- `docs/cosmo.md`: resultados del spike (capacidades verificadas, versión fijada, claves de configuración).

## Reglas de oro

- No modificar nada fuera de `sisventas-v2/`. El legado (`Angular-Frontend`, `Java-Backend`, `bd`) es solo lectura.
- Sin secretos en git: `.env`, certificados y llaves están en `.gitignore`; `gitleaks detect` debe salir limpio. No copiar secretos del legado.
- E/S no bloqueante, deadlines y cancelación (ADR-007). Multiempresa: tenant del token + RLS (ADR-005).
- Si una decisión no está en la spec o en una ADR aceptada: detenerse y preguntar.
- Rama principal `master`. Una tarea de `tasks.md` = una rama `tarea/<spec>-<Tn>` = un PR. Commits convencionales. Sin merge sin revisión del usuario.
- Al terminar una tarea: marcar la casilla en `.specs/<spec>/tasks.md`, actualizar `trazabilidad.md`/`preguntas.md` si corresponde y este archivo si cambian comandos o convenciones.
