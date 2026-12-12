#!/usr/bin/env node
// Conformance shim (coordinator-owned, frozen in R-0): implements the CLI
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
  up: ['dsn', 'dir', 'base-dir', 'out-of-order', 'lock-timeout-ms'],
  down: ['dsn', 'dir', 'base-dir', 'lock-timeout-ms'],
  status: ['dsn', 'dir', 'base-dir'],
  drift: ['dsn', 'dir', 'base-dir'],
  validate: ['label', 'file'],
  'normalize-dsn': ['dsn', 'base-dir'],
  version: []
}
const REQUIRED = {
  up: ['dsn', 'dir'],
  down: ['dsn', 'dir'],
  status: ['dsn', 'dir'],
  drift: ['dsn', 'dir'],
  validate: ['label', 'file'],
  'normalize-dsn': ['dsn'],
  version: []
}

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
    } else {
      if (i + 1 >= args.length) fail(command, `flag --${name} needs a value`, 2)
      value = args[++i]
    }
    if (!allowed.includes(name)) fail(command, `unknown flag --${name}`, 2)
    if (name in flags) fail(command, `flag --${name} given twice`, 2)
    flags[name] = value
  }
  for (const r of REQUIRED[command]) {
    if (!(r in flags)) fail(command, `missing required flag --${r}`, 2)
  }
  if ('out-of-order' in flags && !['error', 'warn'].includes(flags['out-of-order'])) {
    fail(command, '--out-of-order must be error or warn', 2)
  }
  if ('lock-timeout-ms' in flags && !/^[0-9]+$/.test(flags['lock-timeout-ms'])) {
    fail(command, '--lock-timeout-ms must be a non-negative integer', 2)
  }
  return flags
}

function options (command, flags) {
  const o = { dsn: flags.dsn, dir: flags.dir }
  if ('base-dir' in flags) o.baseDir = flags['base-dir']
  if ('out-of-order' in flags) o.outOfOrder = flags['out-of-order']
  if ('lock-timeout-ms' in flags) {
    // As peng-migrate: digits that fit a u64. Above 2^53-1 ms (285,000
    // years) the wait is unbounded either way, so the add-on gets the
    // largest exact JS integer.
    const ms = BigInt(flags['lock-timeout-ms'])
    if (ms > 18446744073709551615n) fail(command, '--lock-timeout-ms must be a non-negative integer', 2)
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
  switch (command) {
    case 'up': result = await addon.up(options(command, flags)); break
    case 'down': result = await addon.down(options(command, flags)); break
    case 'status': result = await addon.status(options(command, flags)); break
    case 'drift': result = await addon.drift(options(command, flags)); break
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
