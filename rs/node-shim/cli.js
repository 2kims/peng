#!/usr/bin/env node
// Conformance shim (first written in R-0): implements the CLI
// contract of docs/rust-compat-contract.md (sections 1, 2 and 7) on top of
// the napi add-on, so every suite that drives `peng-migrate` can drive the
// add-on too (plan C6). The add-on is loaded from $PENG_NODE_ADDON (a
// path to the package directory or to the .node file).
'use strict'

const path = require('node:path')
const readline = require('node:readline')

function loadAddon () {
  const p = process.env.PENG_NODE_ADDON
  if (!p) {
    fail('', 'PENG_NODE_ADDON is not set', 2)
  }
  return require(path.resolve(p))
}

function print (obj) {
  process.stdout.write(JSON.stringify(obj) + '\n')
}

function fail (command, message, code) {
  print({ schema: 1, command, ok: false, error: { category: 'usage', message } })
  process.exit(code)
}

const COMMANDS = {
  up: ['dsn', 'dir', 'stdin', 'base-dir', 'out-of-order', 'lock-timeout-ms', 'require-dir', 'newer', 'checksum-changed', 'atomic', 'dev', 'require-order'],
  down: ['dsn', 'dir', 'stdin', 'base-dir', 'lock-timeout-ms', 'require-order'],
  adopt: ['dsn', 'dir', 'stdin', 'base-dir', 'from-user-version', 'through', 'lock-timeout-ms'],
  status: ['dsn', 'dir', 'stdin', 'base-dir', 'require-dir', 'require-order'],
  drift: ['dsn', 'dir', 'stdin', 'base-dir', 'exit-code', 'require-order'],
  validate: ['label', 'file'],
  'normalize-dsn': ['dsn', 'base-dir'],
  version: []
}
const REQUIRED = {
  up: ['dsn', 'dir'],
  down: ['dsn', 'dir'],
  adopt: ['dsn', 'dir'],
  status: ['dsn', 'dir'],
  drift: ['dsn', 'dir'],
  validate: ['label', 'file'],
  'normalize-dsn': ['dsn'],
  version: []
}
// Switch flags take no value (issue #17: --stdin stands in for --dir;
// adopt's --from-user-version).
const SWITCHES = ['stdin', 'from-user-version', 'require-dir', 'atomic', 'exit-code', 'dev', 'require-order']

function parseFlags (command, args) {
  const allowed = COMMANDS[command]
  const flags = {}
  for (let i = 0; i < args.length; i++) {
    const a = args[i]
    if (!a.startsWith('--')) fail(command, `unexpected argument ${JSON.stringify(a)}`, 2)
    let name = a.slice(2)
    let value
    const eq = name.indexOf('=')
    if (eq >= 0) {
      value = name.slice(eq + 1)
      name = name.slice(0, eq)
      if (SWITCHES.includes(name)) fail(command, `flag --${name} takes no value`, 2)
    } else if (SWITCHES.includes(name)) {
      value = ''
    } else {
      if (i + 1 >= args.length) fail(command, `flag --${name} needs a value`, 2)
      value = args[++i]
    }
    if (!allowed.includes(name)) fail(command, `unknown flag --${name}`, 2)
    if (name in flags) fail(command, `flag --${name} given twice`, 2)
    flags[name] = value
  }
  if ('dir' in flags && 'stdin' in flags) {
    fail(command, 'flags --dir and --stdin are exclusive: give exactly one', 2)
  }
  // As peng-migrate (contract 1): an empty --dir or --file is missing too;
  // an empty --dsn reaches the engine (dsn_invalid) and an empty --label
  // is a label.
  for (const r of REQUIRED[command]) {
    if (r === 'dir' && 'stdin' in flags) continue
    const missing = !(r in flags) || (flags[r] === '' && (r === 'dir' || r === 'file'))
    if (!missing) continue
    if (r === 'dir' && allowed.includes('stdin')) fail(command, 'missing required flag: one of --dir or --stdin', 2)
    fail(command, `missing required flag --${r}`, 2)
  }
  if ('out-of-order' in flags && !['error', 'warn'].includes(flags['out-of-order'])) {
    fail(command, '--out-of-order must be error or warn', 2)
  }
  // As peng-migrate: digits that fit a u64, checked after --out-of-order
  // and before --newer and --checksum-changed, so the same error wins.
  if ('lock-timeout-ms' in flags && (!/^[0-9]+$/.test(flags['lock-timeout-ms']) || BigInt(flags['lock-timeout-ms']) > 18446744073709551615n)) {
    fail(command, '--lock-timeout-ms must be a non-negative integer', 2)
  }
  for (const name of ['newer', 'checksum-changed']) {
    if (name in flags && !['error', 'warn'].includes(flags[name])) {
      fail(command, `--${name} must be error or warn, not ${JSON.stringify(flags[name])}`, 2)
    }
  }
  if (command === 'adopt') {
    // As peng-migrate: exactly one of the two; --through is a migration
    // version (one or more ASCII digits). Checked here, with the other
    // flags, so a bad command line is a usage error before --stdin is read.
    const fromUV = 'from-user-version' in flags
    if (fromUV && 'through' in flags) fail(command, 'adopt: --from-user-version and --through cannot be used together', 2)
    if (!fromUV && !('through' in flags)) fail(command, 'adopt: give --from-user-version or --through <version>', 2)
    if (!fromUV && !/^[0-9]+$/.test(flags.through)) {
      fail(command, `adopt: --through must be a migration version (one or more ASCII digits), not ${JSON.stringify(flags.through)}`, 2)
    }
  }
  return flags
}

// As peng-migrate's --stdin: a JSON array of { version, name, up or
// up_b64, down or down_b64 } on stdin, or an object with that array as
// "migrations" and an "order", with the same messages; any problem
// fails the operation (migrations_dir, exit 1) before the database is
// opened.
class StdinError extends Error {}

let stdinList
let stdinOrder

function stdinMigrations () {
  const bad = message => { throw new StdinError(message) }
  let doc
  try {
    // ignoreBOM keeps a leading BOM in the text, so JSON.parse refuses it
    // as serde_json does.
    const text = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(require('node:fs').readFileSync(0))
    doc = JSON.parse(text)
  } catch (e) {
    bad(`parse migrations from stdin: ${e.message}`)
  }
  // serde_json refuses a \u escape that leaves a lone surrogate;
  // JSON.parse keeps it (and Buffer.from would turn it into U+FFFD).
  const lone = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/
  const wellFormed = v => typeof v === 'string'
    ? !lone.test(v)
    : v === null || typeof v !== 'object' || Object.entries(v).every(([k, x]) => wellFormed(k) && wellFormed(x))
  if (!wellFormed(doc)) bad('parse migrations from stdin: lone surrogate in a string escape')
  if (doc !== null && typeof doc === 'object' && !Array.isArray(doc)) {
    const unknown = Object.keys(doc).find(k => k !== 'migrations' && k !== 'order')
    if (unknown !== undefined) bad(`migrations on stdin: unknown field ${JSON.stringify(unknown)}`)
    if (Object.hasOwn(doc, 'order')) {
      if (typeof doc.order !== 'string') bad('migrations on stdin: "order" must be a string')
      stdinOrder = doc.order
    }
    doc = Object.hasOwn(doc, 'migrations') ? doc.migrations : null
  }
  if (!Array.isArray(doc)) {
    bad('migrations on stdin must be a JSON array of {"version", "name", "up" or "up_b64", "down" or "down_b64"}, or an object with such an array as "migrations" and an "order"')
  }
  const FIELDS = ['version', 'name', 'up', 'up_b64', 'down', 'down_b64']
  const B64 = /^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/
  return doc.map((m, i) => {
    if (m === null || typeof m !== 'object' || Array.isArray(m)) bad(`migrations on stdin: [${i}] must be an object`)
    const at = msg => bad(`migrations on stdin: [${i}]: ${msg}`)
    const unknown = Object.keys(m).find(k => !FIELDS.includes(k))
    if (unknown !== undefined) at(`unknown field ${JSON.stringify(unknown)}`)
    for (const k of FIELDS) {
      if (Object.hasOwn(m, k) && typeof m[k] !== 'string') at(`"${k}" must be a string`)
    }
    if (!Object.hasOwn(m, 'version')) at('"version" must be a string')
    if (!Object.hasOwn(m, 'name')) at('"name" must be a string')
    const body = key => {
      const plain = Object.hasOwn(m, key)
      const b64 = Object.hasOwn(m, `${key}_b64`)
      if (plain === b64) at(`give exactly one of "${key}" and "${key}_b64"`)
      if (plain) return m[key]
      if (!B64.test(m[`${key}_b64`])) at(`"${key}_b64" is not valid base64 (standard alphabet, padded)`)
      return Buffer.from(m[`${key}_b64`], 'base64')
    }
    return { version: m.version, name: m.name, up: body('up'), down: body('down') }
  })
}


function options (command, flags) {
  const o = { dsn: flags.dsn }
  if ('stdin' in flags) {
    o.migrations = stdinList
    if (stdinOrder !== undefined) o.order = stdinOrder
  } else o.dir = flags.dir
  if ('base-dir' in flags) o.baseDir = flags['base-dir']
  if ('out-of-order' in flags) o.outOfOrder = flags['out-of-order']
  // Issues #13, #9, #10: the up guards, as peng-migrate's flags.
  if ('require-dir' in flags) o.requireMigrations = true
  if ('newer' in flags) o.newer = flags.newer
  if ('checksum-changed' in flags) o.checksumChanged = flags['checksum-changed']
  if ('atomic' in flags) o.atomic = true
  if ('dev' in flags) o.dev = true
  if ('require-order' in flags) o.requireOrder = true
  if ('lock-timeout-ms' in flags) {
    // parseFlags checked it fits a u64. Above 2^53-1 ms (285,000 years)
    // the wait is unbounded either way, so the add-on gets the largest
    // exact JS integer.
    const ms = BigInt(flags['lock-timeout-ms'])
    o.lockTimeoutMs = ms > BigInt(Number.MAX_SAFE_INTEGER) ? Number.MAX_SAFE_INTEGER : Number(ms)
  }
  return o
}

async function main () {
  const [command, ...rest] = process.argv.slice(2)
  if (command === 'vectors') {
    if (rest.length !== 1 || rest[0] !== '--stdio') fail('vectors', 'usage: vectors --stdio', 2)
    const addon = loadAddon()
    const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity })
    for await (const line of rl) {
      if (line.trim() === '') continue
      let req
      try {
        req = JSON.parse(line)
      } catch (e) {
        print({ ok: false, error: { category: 'usage', message: `bad request: ${e.message}` } })
        continue
      }
      print(addon.vector(req))
    }
    return 0
  }
  if (!Object.hasOwn(COMMANDS, command || '')) fail(command || '', `unknown command ${JSON.stringify(command || '')}`, 2)
  const flags = parseFlags(command, rest)
  const addon = loadAddon()
  let result
  if ('stdin' in flags) {
    try {
      stdinList = stdinMigrations()
    } catch (e) {
      if (!(e instanceof StdinError)) throw e
      const out = { schema: 1, command, ok: false, error: { category: 'migrations_dir', message: e.message } }
      if (command === 'up') out.applied = []
      if (command === 'adopt') out.adopted = []
      if (command === 'down') out.reverted = null
      print(out)
      return 1
    }
  }
  switch (command) {
    case 'up': result = await addon.up(options(command, flags)); break
    case 'down': result = await addon.down(options(command, flags)); break
    case 'adopt': {
      // parseFlags checked --from-user-version and --through. Engine
      // refusals are usage (exit 2).
      const o = options(command, flags)
      if ('from-user-version' in flags) o.fromUserVersion = true
      else o.through = flags.through
      result = await addon.adopt(o)
      print(result)
      return result.ok ? 0 : (result.error.category === 'usage' ? 2 : 1)
    }
    case 'status': result = await addon.status(options(command, flags)); break
    case 'drift': {
      result = await addon.drift(options(command, flags))
      // As peng-migrate's drift --exit-code: issues make the operation fail
      // with category drift (contract section 4), carrying the issues.
      if ('exit-code' in flags && result.ok && result.issues && result.issues.length > 0) {
        result = {
          schema: 1,
          command: 'drift',
          ok: false,
          error: { category: 'drift', message: `peng/sqlite: drift detected: ${result.issues.length} issue(s)`, issues: result.issues }
        }
      }
      break
    }
    case 'validate': {
      const fs = require('node:fs')
      let body
      try {
        body = fs.readFileSync(flags.file)
      } catch (e) {
        // As Go's oracle and peng-migrate: the operation failed (exit 1).
        print({ schema: 1, command: 'validate', ok: false, error: { category: 'migrations_dir', message: `read ${flags.file}: ${e.message}`, path: flags.file } })
        return 1
      }
      result = addon.validate(flags.label, body)
      break
    }
    case 'normalize-dsn': result = addon.normalizeDsn(flags.dsn, flags['base-dir']); break
    case 'version': {
      const info = addon.engineInfo()
      result = {
        schema: 1,
        command: 'version',
        ok: true,
        engine: 'rust',
        engine_version: info.version,
        sqlite_version: info.sqliteVersion,
        compile_options: info.compileOptions
      }
      break
    }
  }
  print(result)
  return result.ok ? 0 : 1
}

main().then(code => { process.exitCode = code }, err => {
  process.stderr.write(String(err && err.stack ? err.stack : err) + '\n')
  process.exitCode = 3
})
