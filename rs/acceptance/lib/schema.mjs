// A tiny JSON Schema validator: only the keywords peng-migrate.schema.json
// uses. Unknown keywords throw, so a schema change that needs a new keyword is
// noticed instead of silently ignored.

const ANNOTATIONS = new Set(['$schema', '$id', 'title', 'description', '$defs', '$comment']);
const KEYWORDS = new Set([
  '$ref', 'type', 'required', 'additionalProperties', 'properties', 'enum', 'const',
  'pattern', 'minimum', 'maxItems', 'items', 'anyOf', 'allOf', 'not', 'if', 'then', 'else',
]);

function typeOf(v) {
  if (v === null) return 'null';
  if (Array.isArray(v)) return 'array';
  if (typeof v === 'number') return Number.isInteger(v) ? 'integer' : 'number';
  return typeof v; // string, boolean, object
}

function hasType(v, t) {
  const actual = typeOf(v);
  if (t === 'number') return actual === 'number' || actual === 'integer';
  return actual === t;
}

function jsonEqual(a, b) {
  if (a === b) return true;
  if (typeof a !== typeof b || a === null || b === null || typeof a !== 'object') return false;
  if (Array.isArray(a) !== Array.isArray(b)) return false;
  if (Array.isArray(a)) return a.length === b.length && a.every((x, i) => jsonEqual(x, b[i]));
  const ka = Object.keys(a).sort();
  const kb = Object.keys(b).sort();
  return jsonEqual(ka, kb) && ka.every((k) => jsonEqual(a[k], b[k]));
}

function resolveRef(root, ref) {
  if (!ref.startsWith('#')) throw new Error(`unsupported $ref ${ref}`);
  let node = root;
  for (const raw of ref.slice(1).split('/').filter(Boolean)) {
    const key = raw.replace(/~1/g, '/').replace(/~0/g, '~');
    node = node?.[key];
    if (node === undefined) throw new Error(`unresolvable $ref ${ref}`);
  }
  return node;
}

const patternCache = new Map();
function re(p) {
  if (!patternCache.has(p)) patternCache.set(p, new RegExp(p, 'u'));
  return patternCache.get(p);
}

function check(schema, inst, root, at, errs) {
  if (schema === true) return;
  if (schema === false) { errs.push(`${at}: schema false`); return; }
  for (const k of Object.keys(schema)) {
    if (!KEYWORDS.has(k) && !ANNOTATIONS.has(k)) throw new Error(`schema validator: unsupported keyword ${k} at ${at}`);
  }
  if (schema.$ref) check(resolveRef(root, schema.$ref), inst, root, at, errs);
  if (schema.type !== undefined) {
    const types = Array.isArray(schema.type) ? schema.type : [schema.type];
    if (!types.some((t) => hasType(inst, t))) {
      errs.push(`${at}: expected type ${types.join('|')}, got ${typeOf(inst)}`);
      return;
    }
  }
  if (schema.const !== undefined && !jsonEqual(schema.const, inst)) {
    errs.push(`${at}: expected const ${JSON.stringify(schema.const)}, got ${JSON.stringify(inst)}`);
  }
  if (schema.enum && !schema.enum.some((e) => jsonEqual(e, inst))) {
    errs.push(`${at}: ${JSON.stringify(inst)} not in enum ${JSON.stringify(schema.enum)}`);
  }
  if (typeof inst === 'string' && schema.pattern !== undefined && !re(schema.pattern).test(inst)) {
    errs.push(`${at}: ${JSON.stringify(inst)} does not match /${schema.pattern}/`);
  }
  if (typeof inst === 'number' && schema.minimum !== undefined && inst < schema.minimum) {
    errs.push(`${at}: ${inst} < minimum ${schema.minimum}`);
  }
  if (Array.isArray(inst)) {
    if (schema.maxItems !== undefined && inst.length > schema.maxItems) {
      errs.push(`${at}: ${inst.length} items > maxItems ${schema.maxItems}`);
    }
    if (schema.items !== undefined) inst.forEach((x, i) => check(schema.items, x, root, `${at}[${i}]`, errs));
  }
  if (typeOf(inst) === 'object') {
    for (const r of schema.required ?? []) {
      if (!Object.prototype.hasOwnProperty.call(inst, r)) errs.push(`${at}: missing required property ${JSON.stringify(r)}`);
    }
    const props = schema.properties ?? {};
    for (const [k, v] of Object.entries(inst)) {
      if (Object.prototype.hasOwnProperty.call(props, k)) {
        check(props[k], v, root, `${at}.${k}`, errs);
      } else if (schema.additionalProperties === false) {
        errs.push(`${at}: additional property ${JSON.stringify(k)} not allowed`);
      } else if (schema.additionalProperties && typeof schema.additionalProperties === 'object') {
        check(schema.additionalProperties, v, root, `${at}.${k}`, errs);
      }
    }
  }
  if (schema.allOf) for (const s of schema.allOf) check(s, inst, root, at, errs);
  if (schema.anyOf) {
    const branchErrs = [];
    let matched = false;
    for (const s of schema.anyOf) {
      const e = [];
      check(s, inst, root, at, e);
      if (e.length === 0) { matched = true; break; }
      branchErrs.push(e);
    }
    if (!matched) {
      // Report the branch that came closest (fewest errors).
      branchErrs.sort((a, b) => a.length - b.length);
      errs.push(`${at}: matches no anyOf branch; closest branch says: ${branchErrs[0].join('; ')}`);
    }
  }
  if (schema.not) {
    const e = [];
    check(schema.not, inst, root, at, e);
    if (e.length === 0) errs.push(`${at}: must not match ${JSON.stringify(schema.not)}`);
  }
  if (schema.if !== undefined) {
    const e = [];
    check(schema.if, inst, root, at, e);
    if (e.length === 0) { if (schema.then !== undefined) check(schema.then, inst, root, at, errs); }
    else if (schema.else !== undefined) check(schema.else, inst, root, at, errs);
  }
}

/** Returns a list of error strings; empty means valid. */
export function validateSchema(root, instance, ref) {
  const errs = [];
  const start = ref ? resolveRef(root, ref) : root;
  check(start, instance, root, '$', errs);
  return errs;
}
