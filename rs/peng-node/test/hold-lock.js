// Not a test: a child process that takes the database lock and keeps it.
// It runs `up` with a migration whose statement never finishes, so the
// lock stays held until the parent kills it. Usage: node hold-lock.js <dsn>
'use strict'

const peng = require('..')
const { ENDLESS_SELECT } = require('./helpers')

const dsn = process.argv[2]
peng.up({
  dsn,
  migrations: [{ version: '9000', name: 'hold', up: ENDLESS_SELECT, down: 'SELECT 1;\n' }]
}).then(r => {
  // Only reached if the statement somehow ends.
  process.stdout.write(JSON.stringify(r) + '\n')
  process.exitCode = 1
})
process.stdout.write('started\n')
