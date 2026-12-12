// Entry point for `node --test rs/peng-node/test/` (Node 22 loads a
// directory argument as a module, so this file is what runs).
'use strict'

require('./api.test.js')
require('./cancel.test.js')
require('./concurrency.test.js')
require('./json.test.js')
