#!/usr/bin/env node
// A deliberately broken engine for tests/oracle.rs. FAKE_ENGINE_MODE picks
// the defect; every mode handles both plain commands and `vectors --stdio`.
//
//   internal   well-formed answers, all with error category "internal"
//   silent     exits 0 without output
//   two-lines  two JSON objects where one is due
//   not-json   prints text that is not JSON
//   no-newline one JSON object without the trailing newline
//   exit3      a well-formed answer, then exit status 3
//   abort      dies by a signal
//   hang       never answers
//   wrong-id   vectors: answers with another id
//   short      vectors: answers only the first request, then exits 0
'use strict'

const readline = require('node:readline')

const mode = process.env.FAKE_ENGINE_MODE || ''
const args = process.argv.slice(2)
const command = args[0] || ''

function write (s) {
  process.stdout.write(s)
}

function answer (obj, code) {
  write(JSON.stringify(obj) + '\n')
  process.exitCode = code
}

const internal = { category: 'internal', message: 'fake engine: internal' }

function commandMode () {
  const envelope = { schema: 1, command, ok: false, error: internal }
  if (command === 'up') envelope.applied = []
  switch (mode) {
    case 'internal': return answer(envelope, 1)
    case 'silent': return
    case 'two-lines': write(JSON.stringify(envelope) + '\n'); return answer(envelope, 1)
    case 'not-json': return write('hello\n')
    case 'no-newline': return write(JSON.stringify(envelope))
    case 'exit3': return answer(envelope, 3)
    case 'abort': return process.kill(process.pid, 'SIGKILL')
    case 'hang': return setInterval(() => {}, 1000)
    default: return answer(envelope, 1)
  }
}

function vectorsMode () {
  if (mode === 'hang') return setInterval(() => {}, 1000)
  if (mode === 'silent') return
  if (mode === 'abort') return process.kill(process.pid, 'SIGKILL')
  const rl = readline.createInterface({ input: process.stdin })
  let n = 0
  rl.on('line', (line) => {
    const req = JSON.parse(line)
    n++
    const resp = { id: req.id, ok: false, error: internal }
    switch (mode) {
      case 'internal': return write(JSON.stringify(resp) + '\n')
      case 'two-lines': return write(JSON.stringify(resp) + '\n' + JSON.stringify(resp) + '\n')
      case 'not-json': return write('hello\n')
      case 'no-newline': return write(JSON.stringify(resp))
      case 'wrong-id': resp.id = 'other-' + req.id; return write(JSON.stringify(resp) + '\n')
      case 'short':
        if (n === 1) write(JSON.stringify(resp) + '\n')
        return
      default: return write(JSON.stringify(resp) + '\n')
    }
  })
  rl.on('close', () => {
    process.exitCode = mode === 'exit3' ? 3 : 0
  })
}

if (command === 'vectors' && args[1] === '--stdio') {
  vectorsMode()
} else {
  commandMode()
}
