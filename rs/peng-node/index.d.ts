// Frozen in R-0 (coordinator-owned): the JavaScript surface of the peng
// add-on. Results have the shapes of the CLI JSON
// (docs/rust-compat-contract.md section 2, rs/schema/peng-migrate.schema.json)
// without the `schema` and `command` keys' guarantees changing. Operation
// failures resolve with `ok: false`; only misuse (bad argument types)
// throws or rejects.

/** Bytes taken as-is (Buffer is a Uint8Array). */
export type Bytes = Buffer | Uint8Array | ArrayBufferView

export interface MigrationInput {
  version: string
  name: string
  up: Bytes | string
  down: Bytes | string
}

export interface Options {
  /** Any DSN the contract accepts (section 5.9). */
  dsn: string
  /** A migrations directory; exactly one of `dir` and `migrations`. */
  dir?: string
  /** In-memory migrations (for example bundled with the app). */
  migrations?: MigrationInput[]
  /**
   * With `migrations`: the content of the project's migration order file
   * (`.peng/migrations/order`), if it has one. Without it migrations are
   * applied in version order. `dir` reads the file itself. `adopt` refuses
   * it for now (`usage`).
   */
  order?: string
  /** A missing migration order is an error (`migration_order`), in `adopt` too. */
  requireOrder?: boolean
  /**
   * `up` on a development database: also apply migrations that are not in
   * the migration order file yet. Never set it for a shared database.
   */
  dev?: boolean
  /** Directory a relative database path resolves against. */
  baseDir?: string
  outOfOrder?: 'error' | 'warn'
  /** Bound on the cross-process lock wait; absent waits forever. */
  lockTimeoutMs?: number
  /**
   * `up` only (other operations check the type and ignore it): called on
   * the JavaScript thread with each progress event, in order, all before
   * the promise settles (contract 1.1). What it throws, or a promise it
   * returns rejects with, is ignored; the run goes on. The engine never
   * waits for it.
   */
  onProgress?: (event: ProgressEvent) => void
  /**
   * `up` and `status` fail (`migrations_dir`) when `dir` does not exist or
   * holds no migrations, or `migrations` is empty, before anything is created.
   */
  requireMigrations?: boolean
  /** `up`: an applied version above the highest migration (`newer_database`). Absent is off. */
  newer?: 'error' | 'warn'
  /** `up`: an applied migration whose up body changed (`drift`). Absent is off. */
  checksumChanged?: 'error' | 'warn'
  /**
   * `up` applies every pending migration in one transaction; on failure nothing is applied.
   * With `onProgress`, every `migration_applied` comes after the one commit.
   */
  atomic?: boolean
}

/** A progress event of `up` (contract 1.1); `peng-migrate up --progress` writes the same objects. */
export type ProgressEvent =
  | { event: 'lock_wait'; timeout_ms: number | null }
  | { event: 'lock_acquired' }
  | { event: 'migration_started'; version: string; name: string }
  | { event: 'migration_applied'; version: string; name: string; duration_ms: number }

/**
 * `adopt` (contract 5.11): exactly one of `through` (the exact version of
 * one of the migrations, any naming, such as `'20260101120000'` or
 * `'0084'`: every migration that sorts at or below it is adopted) and
 * `fromUserVersion: true` (the migration whose counter is
 * `PRAGMA user_version`; counter versions only). Anything else, or a
 * `through` that is not a string, is misuse (TypeError); a string that is
 * not a version resolves with `usage`.
 */
export type AdoptOptions = Options & (
  | { fromUserVersion: true; through?: undefined }
  | { through: string; fromUserVersion?: undefined }
)

export type Category =
  | 'usage' | 'dsn_invalid' | 'database_not_found' | 'migrations_dir'
  | 'migration_pair' | 'out_of_order' | 'empty_migration' | 'validation'
  | 'directive' | 'lock' | 'sql' | 'fk_violation' | 'fk_toggle'
  | 'bookkeeping' | 'missing_files' | 'cancelled' | 'newer_database'
  | 'drift' | 'atomic_unsupported' | 'migration_order' | 'internal'

export interface Violation {
  table: string
  columns: string
  values: string
  parent: string
  /** Rows with this key not there before the migration; 0 only under `off-strict`. */
  new_rows: number
  /** Rows with this key that were already there; present only under `off-strict`. */
  existing_rows?: number
}

export interface EngineError {
  category: Category
  message: string
  path?: string
  file?: string
  line?: number
  what?: string
  version?: string
  name?: string
  other_name?: string
  missing?: 'up' | 'down'
  direction?: 'up' | 'down'
  head?: string
  migrations?: string[]
  sqlite_code?: string
  sqlite_message?: string
  violations?: Violation[]
  more?: number
  cancelled?: boolean
  /** `drift`: the issues, as `drift` reports them. */
  issues?: DriftIssue[]
}

export interface MigrationId { version: string; name: string }

interface Envelope<C extends string> {
  schema: 1
  command: C
  ok: boolean
  error?: EngineError
}

export interface UpResult extends Envelope<'up'> {
  applied: MigrationId[]
  /** Guards set to 'warn' that found their condition; absent when none did. */
  warnings?: EngineError[]
}
/** `adopted` has the shape of `up`'s `applied`; empty for a no-op. */
export interface AdoptResult extends Envelope<'adopt'> { adopted: MigrationId[] }
export interface DownResult extends Envelope<'down'> { reverted?: MigrationId | null }

export interface MigrationStatus {
  version: string
  name: string
  applied: boolean
  applied_at?: string
  duration_ms?: number
  checksum_changed?: true
  out_of_order?: true
  /** Not in the migration order file yet. */
  unordered?: true
  applied_checksum: string
  current_checksum: string
}

export interface StatusResult extends Envelope<'status'> { migrations?: MigrationStatus[] }

export interface DriftIssue {
  kind: 'checksum_changed' | 'orphaned' | 'out_of_order' | 'order_mismatch'
  version: string
  name: string
  detail: string
}

export interface DriftResult extends Envelope<'drift'> { issues?: DriftIssue[]; count?: number }
export interface ValidateResult extends Envelope<'validate'> {}
export interface NormalizeDsnResult extends Envelope<'normalize-dsn'> { dsn?: string }

export interface EngineInfo {
  version: string
  sqliteVersion: string
  compileOptions: string[]
}

/** Applies pending migrations. Aborting stops a lock wait and interrupts SQL. */
export function up(o: Options, signal?: AbortSignal): Promise<UpResult>
/** Reverts the most recently applied migration. */
export function down(o: Options, signal?: AbortSignal): Promise<DownResult>
/**
 * Records, without running them, the migrations a database built by another
 * runner already has, through the version `through` or the counter in
 * `PRAGMA user_version`. A no-op (`adopted: []`) when the file is missing
 * or empty (nothing is created), when bookkeeping already has rows, or at
 * user_version 0, so `adopt` then `up` can run on every start.
 */
export function adopt(o: AdoptOptions, signal?: AbortSignal): Promise<AdoptResult>
/** Never creates the database and never takes the lock. */
export function status(o: Options): Promise<StatusResult>
export function drift(o: Options): Promise<DriftResult>
export function validate(label: string, sql: Bytes | string): ValidateResult
export function normalizeDsn(dsn: string, baseDir?: string): NormalizeDsnResult
export function engineInfo(): EngineInfo
/**
 * One request of the vectors protocol (contract section 7) answered in
 * process. Used by the conformance shim; not a stable product API.
 */
/** Any JSON value; a non-object gets a protocol usage response, as `vectors --stdio` gives. Throws TypeError only when the argument is missing. */
export function vector(request: unknown): Record<string, unknown>
