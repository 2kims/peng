// A small JSON Schema (draft 2020-12) validator: exactly the keywords
// rs/schema/peng-migrate.schema.json uses (as rs/peng-migrate/tests/support/
// schema.rs does for the CLI). Any other keyword throws, so the schema
// cannot grow a keyword this validator silently ignores. No dependencies.
'use strict'

const path = require('node:path')

const SCHEMA_PATH = path.join(__dirname, '..', '..', 'schema', 'peng-migrate.schema.json')
const ROOT = require(SCHEMA_PATH)

const ANNOTATIONS = new Set(['$schema', '$id', 'title', 'description', '$defs'])

function typeOf (v) {
  if (v === null) return 'null'
  if (Array.isArray(v)) return 'array'
  return typeof v
}

function hasType (t, v) {
  switch (t) {
    case 'null': return v === null
    case 'boolean': return typeof v === 'boolean'
    case 'string': return typeof v === 'string'
    case 'integer': return Number.isInteger(v)
    case 'number': return typeof v === 'number' && Number.isFinite(v)
    case 'array': return Array.isArray(v)
    case 'object': return typeOf(v) === 'object'
    default: throw new Error(`unsupported type ${JSON.stringify(t)}`)
  }
}

function deepEqual (a, b) {
  return JSON.stringify(canon(a)) === JSON.stringify(canon(b))
}

function canon (v) {
  if (Array.isArray(v)) return v.map(canon)
  if (typeOf(v) === 'object') {
    return Object.fromEntries(Object.keys(v).sort().map(k => [k, canon(v[k])]))
  }
  return v
}

function resolveRef (ref) {
  if (!ref.startsWith('#/')) throw new Error(`unsupported $ref ${ref}`)
  let s = ROOT
  for (const part of ref.slice(2).split('/')) {
    s = s[part]
    if (s === undefined) throw new Error(`dangling $ref ${ref}`)
  }
  return s
}

function check (schema, inst, at, out) {
  if (schema === true) return
  if (schema === false) {
    out.push(`${at}: the false schema matches nothing`)
    return
  }
  if (typeOf(schema) !== 'object') throw new Error(`schema at ${at} is ${JSON.stringify(schema)}`)
  const isObj = typeOf(inst) === 'object'
  for (const [k, v] of Object.entries(schema)) {
    if (ANNOTATIONS.has(k)) continue
    switch (k) {
      case 'type': {
        const types = Array.isArray(v) ? v : [v]
        if (!types.some(t => hasType(t, inst))) out.push(`${at}: ${JSON.stringify(inst)} is not of type ${JSON.stringify(v)}`)
        break
      }
      case 'enum':
        if (!v.some(e => deepEqual(e, inst))) out.push(`${at}: ${JSON.stringify(inst)} is not one of ${JSON.stringify(v)}`)
        break
      case 'const':
        if (!deepEqual(v, inst)) out.push(`${at}: ${JSON.stringify(inst)} is not ${JSON.stringify(v)}`)
        break
      case 'required':
        if (isObj) {
          for (const n of v) if (!Object.hasOwn(inst, n)) out.push(`${at}: missing required property ${JSON.stringify(n)}`)
        }
        break
      case 'properties':
        if (isObj) {
          for (const [n, sub] of Object.entries(v)) {
            if (Object.hasOwn(inst, n)) check(sub, inst[n], `${at}.${n}`, out)
          }
        }
        break
      case 'additionalProperties':
        if (isObj) {
          const declared = schema.properties || {}
          for (const [n, child] of Object.entries(inst)) {
            if (!Object.hasOwn(declared, n)) check(v, child, `${at}.${n}`, out)
          }
        }
        break
      case 'items':
        if (Array.isArray(inst)) inst.forEach((c, i) => check(v, c, `${at}[${i}]`, out))
        break
      case 'maxItems':
        if (Array.isArray(inst) && inst.length > v) out.push(`${at}: ${inst.length} items, at most ${v} allowed`)
        break
      case 'minimum':
        if (typeof inst === 'number' && inst < v) out.push(`${at}: ${inst} is less than ${v}`)
        break
      case 'pattern':
        if (typeof inst === 'string' && !new RegExp(v, 'u').test(inst)) out.push(`${at}: ${JSON.stringify(inst)} does not match ${v}`)
        break
      case '$ref':
        check(resolveRef(v), inst, at, out)
        break
      case 'anyOf': {
        const ok = v.some(sub => {
          const o = []
          check(sub, inst, at, o)
          return o.length === 0
        })
        if (!ok) out.push(`${at}: matches none of anyOf`)
        break
      }
      case 'allOf':
        for (const sub of v) check(sub, inst, at, out)
        break
      case 'not': {
        const o = []
        check(v, inst, at, o)
        if (o.length === 0) out.push(`${at}: matches a schema under not`)
        break
      }
      case 'if': {
        const o = []
        check(v, inst, at, o)
        const branch = o.length === 0 ? schema.then : schema.else
        if (branch !== undefined) check(branch, inst, at, out)
        break
      }
      case 'then':
      case 'else':
        break // handled with `if`
      default:
        throw new Error(`unsupported keyword ${JSON.stringify(k)} at ${at}`)
    }
  }
}

/** The violations of the CLI output schema (empty when valid). */
function violations (instance) {
  const out = []
  check(ROOT, instance, '$', out)
  return out
}

module.exports = { violations, SCHEMA_PATH }
