// Router en modo producción, dentro de sv-internal (lo lanza produccion_test.go): qué admite y cuánto agrega a una
// consulta trivial frente a llamar directo al subgrafo (GQL-NF1). TOKEN llega por el entorno.
import http from 'k6/http';
import { Counter, Trend } from 'k6/metrics';

const t = { router: new Trend('router', true), directo: new Trend('directo', true) };
const errores = new Counter('errores');
const escenario = (exec, startTime) => ({
  exec, startTime, executor: 'constant-arrival-rate', rate: 100, timeUnit: '1s', duration: '10s', preAllocatedVUs: 20,
});
export const options = {
  scenarios: { calentar: Object.assign(escenario('calentar', '0s'), { duration: '3s' }), directo: escenario('directo', '4s'), router: escenario('router', '15s') },
};

const H = { headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${__ENV.TOKEN}` } };
const PERSISTIDA = JSON.stringify({ extensions: { persistedQuery: { version: 1, sha256Hash: __ENV.HASH } } });
const post = (url, cuerpo, p) => http.post(url, cuerpo, p || H);
const DIRECTO = 'http://organizacion:8080/graphql';

export function setup() {
  const q = (query) => JSON.stringify({ query });
  const casos = {
    'persistida': [post(__ENV.ROUTER, PERSISTIDA), 200, 'horaServidor'],
    'persistida sin token': [post(__ENV.ROUTER, PERSISTIDA, { headers: { 'Content-Type': 'application/json' } }), 401],
    'no persistida': [post(__ENV.ROUTER, q('{ horaServidor }')), 403],
    'introspección': [post(__ENV.ROUTER, q('{ __schema { types { name } } }')), 403],
  };
  for (const [nombre, [r, estado, texto]] of Object.entries(casos)) {
    if (r.status !== estado || (texto && !r.body.includes(texto))) throw new Error(`${nombre}: ${r.status} ${r.body}`);
  }
}

function medir(serie, url, cuerpo) {
  const r = post(url, cuerpo);
  if (r.status !== 200 || !r.body.includes('horaServidor')) errores.add(1);
  else if (serie) serie.add(r.timings.duration);
}
const directa = JSON.stringify({ query: '{ horaServidor }' });
export const calentar = () => { medir(null, __ENV.ROUTER, PERSISTIDA); medir(null, DIRECTO, directa); };
export const directo = () => medir(t.directo, DIRECTO, directa);
export const router = () => medir(t.router, __ENV.ROUTER, PERSISTIDA);

export function handleSummary(d) {
  const de = (m) => ({ med: m.values.med, p95: m.values['p(95)'] });
  const total = (m) => (m ? m.values.count : 0);
  return { stdout: JSON.stringify({
    router: de(d.metrics.router), directo: de(d.metrics.directo), errores: total(d.metrics.errores), omitidas: total(d.metrics.dropped_iterations),
  }) + '\n' };
}
