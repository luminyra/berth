// berth's plugin host: runs one install's hosted plugin, an npm package in
// magpie's community plugin format (an OpenCode v1 server plugin whose
// tool hook gives tools), under Bun.
//
// Parts of it are adapted from magpie's plugin host (internal/plugin/
// host.js, https://github.com/yetone/magpie), MIT License, Copyright (c)
// 2026 yetone: how a package's entries and plugin functions are found, the
// zod to JSON Schema translation, argument parsing and how a result reads.
//
// Modes:
//
//   bun host.mjs serve
//     One JSON message a line on stdin and stdout. berth → host:
//     {id, method: "load", params: {dir, options, network}} answers
//     {id, result: {tools: [{name, description, schema}], event: boolean}};
//     {id, method: "event", params: {event, ms}} answers
//     {id, result: {delivered: true}};
//     {id, method: "call", params: {name, args, ms, agent}} answers
//     {id, result: {text, isError}}. A failure of the host itself answers
//     {id, error: {message}}. Unasked, the host sends {event: "log", level,
//     message}. The credentials are in the environment berth started it
//     with.
//
//   bun host.mjs job <url> <ticket>
//     For a sandbox: fetches its job from berth with a one-time ticket (the
//     package's URL and integrity, the environment, the options, the
//     network allowlist and the call), runs it and writes one line, {result}
//     or {error}, to stdout. Nothing secret is on the command line.
//
//   bun host.mjs job-file <path>
//     A restricted sandbox reads one line of JSON and the raw package
//     from shared memory. It needs no network route back to berth.

import { createHash } from "node:crypto"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"
import readline from "node:readline"
import { spawnSync } from "node:child_process"
import { pathToFileURL } from "node:url"

const TOOL_NAME = /^[A-Za-z0-9_-]{1,48}$/
const INDEX_FILES = ["index.ts", "index.tsx", "index.js", "index.mjs", "index.cjs"]
const DEFAULT_MS = 55_000

const out = (msg) => process.stdout.write(JSON.stringify(msg) + "\n")
const log = (level, ...parts) => logSink(level, parts.map((p) => (typeof p === "string" ? p : safeJSON(p))).join(" ").slice(0, 4000))
let logSink = () => {}

function safeJSON(v) {
  try {
    return JSON.stringify(v)
  } catch {
    return String(v)
  }
}

// ---- network ---------------------------------------------------------------
//
// fetch reaches only the hosts the manifest lists ("api.example.com" or
// "*.example.com"). It is a guard against mistakes, not a boundary: the
// sandbox's egress policy is the boundary.

function guardNetwork(hosts) {
  const allowed = (h) => hosts.some((p) => (p.startsWith("*.") ? h.endsWith(p.slice(1)) : h === p))
  const real = globalThis.fetch
  globalThis.fetch = (input, init) => {
    let u
    try {
      u = new URL(typeof input === "string" ? input : input instanceof URL ? input.href : input.url)
    } catch {
      return Promise.reject(new TypeError("berth: fetch needs an absolute URL"))
    }
    if (u.protocol !== "https:" && u.protocol !== "http:") return Promise.reject(new TypeError(`berth: fetch of ${u.protocol} is not allowed`))
    if (!allowed(u.hostname)) return Promise.reject(new TypeError(`berth: the plugin may not reach ${u.hostname}; its manifest lists the hosts it reaches`))
    return real(input, init)
  }
}

// ---- loading ---------------------------------------------------------------

function readJSON(p) {
  try {
    return JSON.parse(fs.readFileSync(p, "utf8"))
  } catch {
    return undefined
  }
}

// entries are the files a package's server side loads from, as OpenCode and
// magpie look for them: exports["./server"], main, exports["."], else an
// index file.
function entries(dir, pkg) {
  const out = []
  const add = (v) => typeof v === "string" && v.trim() && out.push(path.resolve(dir, v.trim()))
  const pick = (x) => (typeof x === "string" ? x : x?.import ?? x?.default)
  if (pkg) {
    const ex = pkg.exports && typeof pkg.exports === "object" && !Array.isArray(pkg.exports) ? pkg.exports : undefined
    if (ex) add(pick(ex["./server"]))
    add(pkg.main)
    if (ex) add(pick(ex["."]))
    if (typeof pkg.exports === "string") add(pkg.exports)
  }
  for (const f of INDEX_FILES) {
    const p = path.join(dir, f)
    if (fs.existsSync(p)) out.push(p)
  }
  const inside = [...new Set(out)].filter((p) => p === dir || p.startsWith(dir + path.sep))
  if (inside.length === 0) throw new Error(`${pkg?.name || "the package"} names no file to load (no main or exports, no index file)`)
  return inside
}

// servers are the plugin functions a module exports: default {id?, server}
// (OpenCode v1), else every function it exports, or {server} objects.
function servers(mod) {
  const d = mod.default
  if (d && typeof d === "object" && ("server" in d || "id" in d || "tui" in d)) {
    return typeof d.server === "function" ? [d.server] : []
  }
  const seen = new Set()
  const out = []
  for (const v of Object.values(mod)) {
    if (seen.has(v)) continue
    seen.add(v)
    if (typeof v === "function") out.push(v)
    else if (v && typeof v === "object" && typeof v.server === "function") out.push(v.server)
  }
  return out
}

// client answers what a plugin asks OpenCode's client for: logs are
// passed on, toasts dropped, anything else {data: undefined}.
function makeClient() {
  const answer = async () => ({ data: undefined })
  const node = (pathParts) =>
    new Proxy(answer, {
      get(_, key) {
        if (key === "then") return undefined
        const p = [...pathParts, String(key)]
        if (p.join(".") === "app.log") {
          return async (o) => {
            const b = o?.body ?? o ?? {}
            log(String(b.level ?? "info"), String(b.message ?? ""))
            return { data: true }
          }
        }
        return node(p)
      },
    })
  return node([])
}

let tools = new Map()
let eventHooks = []
let workdir = process.cwd()

async function load({ dir, options, network }) {
  dir = path.resolve(dir)
  guardNetwork(Array.isArray(network) ? network : [])
  const opts = options && typeof options === "object" ? options : {}
  const input = {
    client: makeClient(),
    project: { id: "berth", worktree: workdir, vcs: undefined, time: { created: Date.now() } },
    directory: workdir,
    worktree: workdir,
    experimental_workspace: { register() {} },
    serverUrl: new URL("http://127.0.0.1:4096"),
    $: () => {
      throw new Error("berth runs no shell commands for plugins")
    },
    // magpie's own: the plugin's options as the user set them.
    magpie: {
      option: (name) => opts[name],
      options: () => ({ ...opts }),
      load() {},
      usage() {},
      account: () => "",
    },
  }
  const found = new Map()
  const listeners = []
  const pkg = readJSON(path.join(dir, "package.json"))
  const subscribed = Array.isArray(pkg?.berth?.events) && pkg.berth.events.length > 0
  for (const file of entries(dir, pkg)) {
    const mod = await import(pathToFileURL(file).href)
    for (const fn of servers(mod)) {
      const hooks = await fn(input, opts)
      if (subscribed && typeof hooks?.event === "function") listeners.push(hooks.event.bind(hooks))
      const t = hooks?.tool
      if (!t || typeof t !== "object") continue
      for (const [name, def] of Object.entries(t)) {
        if (TOOL_NAME.test(name) && def && typeof def.execute === "function") found.set(name, def)
      }
    }
    if (found.size > 0 || listeners.length > 0) break
  }
  tools = found
  eventHooks = listeners
  return { event: listeners.length > 0, tools: [...found].map(([name, def]) => ({ name, description: String(def.description ?? "").slice(0, 2000), schema: schemaOf(def.args) })) }
}

// ---- schemas ---------------------------------------------------------------

// jsonSchema is a zod schema (v3 or v4) as JSON Schema, or a JSON Schema
// as it is. What it can't read is {}: any value.
function jsonSchema(z, depth = 0) {
  if (!z || typeof z !== "object" || depth > 16) return {}
  const desc = (o) => {
    const d = typeof z.description === "string" ? z.description : z._def?.description
    if (d) o.description = d
    return o
  }
  const v4 = z._zod?.def
  const v3 = z._def
  if (!v4 && !v3) return z
  const d = v4 ?? v3
  const kind = v4 ? d.type : String(d.typeName ?? "").replace(/^Zod/, "").toLowerCase()
  const inner = (x) => jsonSchema(x, depth + 1)
  switch (kind) {
    case "string": return desc({ type: "string" })
    case "number": return desc({ type: d.format === "safeint" || d.checks?.some?.((c) => c.kind === "int" || c._zod?.def?.format === "safeint") ? "integer" : "number" })
    case "int": case "bigint": return desc({ type: "integer" })
    case "boolean": return desc({ type: "boolean" })
    case "null": return desc({ type: "null" })
    case "enum": return desc({ type: "string", enum: v4 ? Object.values(d.entries ?? {}) : [...(d.values ?? [])] })
    case "literal": {
      const vals = v4 ? d.values ?? [] : [d.value]
      return desc(vals.length === 1 ? { const: vals[0] } : { enum: vals })
    }
    case "array": return desc({ type: "array", items: inner(v4 ? d.element : d.type) })
    case "object": return desc(objectSchema(typeof d.shape === "function" ? d.shape() : d.shape, depth + 1))
    case "optional": case "nullable": case "default": case "readonly": case "catch": case "prefault": {
      const o = { ...inner(d.innerType), ...desc({}) }
      if (kind === "default") try { o.default = typeof d.defaultValue === "function" ? d.defaultValue() : d.defaultValue } catch {}
      return o
    }
    case "union": return desc({ anyOf: (d.options ?? []).map(inner) })
    case "record": return desc({ type: "object", additionalProperties: inner(d.valueType) })
    default: return desc({})
  }
}

function optionalIn(z) {
  const t = z?._zod?.def?.type ?? String(z?._def?.typeName ?? "").replace(/^Zod/, "").toLowerCase()
  if (z?._zod?.optin === "optional") return true
  return t === "optional" || t === "default"
}

function objectSchema(shape, depth = 0) {
  const properties = {}
  const required = []
  for (const [k, v] of Object.entries(shape ?? {})) {
    properties[k] = jsonSchema(v, depth)
    if (!optionalIn(v)) required.push(k)
  }
  return { type: "object", properties, ...(required.length ? { required } : {}) }
}

// schemaOf is a tool's arguments as JSON Schema: a zod shape, a zod object
// or a JSON Schema object.
function schemaOf(args) {
  try {
    if (!args || typeof args !== "object") return { type: "object", properties: {} }
    if (args._zod || args._def) return jsonSchema(args)
    if (typeof args.type === "string" || args.properties) return args
    return objectSchema(args)
  } catch {
    return { type: "object", properties: {} }
  }
}

// parsedArgs are args as the tool's zod schema parses them, as OpenCode
// does before execute. A JSON Schema is the tool's own to check.
function parsedArgs(name, schema, args) {
  args = args && typeof args === "object" && !Array.isArray(args) ? args : {}
  const fail = (r) => {
    const issues = r.error?.issues ?? []
    const why = issues.map((i) => `${(i.path ?? []).join(".") || "arguments"}: ${i.message}`).join("; ")
    throw Object.assign(new Error(`${name}'s arguments are wrong: ${why || r.error?.message || "refused"}`), { tool: true })
  }
  if (!schema || typeof schema !== "object") return args
  if (typeof schema.safeParse === "function") {
    const r = schema.safeParse(args)
    if (!r.success) fail(r)
    return r.data
  }
  if (schema._zod || schema._def || typeof schema.type === "string" || schema.properties) return args
  const out = { ...args }
  for (const [k, z] of Object.entries(schema)) {
    if (typeof z?.safeParse !== "function") continue
    const r = z.safeParse(args[k])
    if (!r.success) fail({ error: { issues: (r.error?.issues ?? [{ message: r.error?.message }]).map((i) => ({ ...i, path: [k, ...(i.path ?? [])] })) } })
    if (r.data === undefined) delete out[k]
    else out[k] = r.data
  }
  return out
}

// ---- calls -----------------------------------------------------------------

const took = (ms) => (ms % 1000 ? `${ms}ms` : `${ms / 1000}s`)

// call runs a tool within ms. What it returns reads as magpie reads it: a
// string as it is, {output} as its output, anything else as JSON. A throw is
// a tool error the model reads.
async function call({ name, args, ms, agent }) {
  const def = tools.get(name)
  if (!def) return { text: `The plugin has no tool ${name}.`, isError: true }
  ms = ms > 0 ? Math.min(ms, DEFAULT_MS) : DEFAULT_MS
  const abort = AbortSignal.timeout(ms)
  const ctx = { sessionID: "", messageID: "", callID: "", agent: agent ?? "", directory: workdir, worktree: workdir, abort, metadata() {} }
  try {
    const parsed = parsedArgs(name, def.args, args)
    const result = await Promise.race([
      Promise.resolve().then(() => def.execute(parsed, ctx)),
      new Promise((_, reject) => abort.addEventListener("abort", () => reject(new Error(`${name} took longer than ${took(ms)}`)), { once: true })),
    ])
    if (typeof result === "string") return { text: result }
    if (result && typeof result === "object" && typeof result.output === "string") return { text: result.output }
    return { text: result === undefined ? "" : JSON.stringify(result) }
  } catch (e) {
    return { text: String(e?.message ?? e).slice(0, 8000), isError: true }
  }
}

// Exceptions and timeouts must reach the queue so it can retry the same ID.
async function deliver({ event, ms }) {
  if (!eventHooks.length) throw new Error("the plugin has no event hook")
  const abort = AbortSignal.timeout(ms > 0 ? Math.min(ms, DEFAULT_MS) : DEFAULT_MS)
  const timeout = new Promise((_, reject) => abort.addEventListener("abort", () => reject(new Error("event timed out")), { once: true }))
  for (const hook of eventHooks) {
    abort.throwIfAborted()
    await Promise.race([Promise.resolve().then(() => hook({ event, abort })), timeout])
  }
  return { delivered: true }
}

// ---- serve -----------------------------------------------------------------

async function serve() {
  logSink = (level, message) => out({ event: "log", level, message })
  console.log = (...a) => log("info", ...a)
  console.info = console.log
  console.warn = (...a) => log("warn", ...a)
  console.error = (...a) => log("error", ...a)
  console.debug = () => {}
  const rl = readline.createInterface({ input: process.stdin })
  for await (const line of rl) {
    let msg
    try {
      msg = JSON.parse(line)
    } catch {
      continue
    }
    const { id, method, params } = msg
    const answer = (p) =>
      p.then(
        (result) => out({ id, result }),
        (e) => out({ id, error: { message: String(e?.message ?? e).slice(0, 8000) } }),
      )
    if (method === "load") await answer(load(params ?? {}))
    else if (method === "call") answer(call(params ?? {}))
    else if (method === "event") answer(deliver(params ?? {}))
    else if (method === "shutdown") process.exit(0)
    else out({ id, error: { message: `unknown method ${method}` } })
  }
  process.exit(0)
}

// ---- job -------------------------------------------------------------------

async function job(url, ticket) {
  const real = globalThis.fetch
  const get = async (u) => {
    const r = await real(u, { headers: { authorization: `Bearer ${ticket}` }, redirect: "error" })
    if (!r.ok) throw new Error(`berth answered ${r.status} for ${new URL(u).pathname}`)
    return r
  }
  const spec = await (await get(url)).json()
  const tgz = Buffer.from(await (await get(new URL(spec.package_url, url).href)).arrayBuffer())
  return runJob(spec, tgz)
}

async function fileJob(file) {
  const fd = fs.openSync(file, "r")
  let data
  try {
    fs.unlinkSync(file)
    data = fs.readFileSync(fd)
  } finally {
    fs.closeSync(fd)
  }
  const end = data.indexOf(10)
  if (end < 0) throw new Error("missing job header")
  return runJob(JSON.parse(data.toString("utf8", 0, end)), data.subarray(end + 1))
}

async function runJob(spec, tgz) {
  const digest = "sha512-" + createHash("sha512").update(tgz).digest("base64")
  if (digest !== spec.integrity) throw new Error("the package does not match its integrity")
  const root = path.join(os.tmpdir(), "berth-packages", createHash("sha256").update(spec.integrity).digest("hex"))
  const dir = path.join(root, "package")
  if (!fs.existsSync(path.join(dir, "package.json"))) {
    // Two replicas can inspect a new cell together. Publish only a
    // complete package, never an entry point still being extracted.
    fs.mkdirSync(path.dirname(root), { recursive: true })
    const staging = fs.mkdtempSync(root + "-")
    try {
      const file = path.join(staging, "package.tgz")
      fs.writeFileSync(file, tgz)
      const r = spawnSync("tar", ["-xzf", file, "-C", staging, "--no-same-owner", "--no-same-permissions"], { stdio: "ignore" })
      if (r.status !== 0) throw new Error("the package did not unpack")
      fs.unlinkSync(file)
      try {
        fs.renameSync(staging, root)
      } catch (err) {
        if (!["ENOTEMPTY", "EEXIST"].includes(err.code) || !fs.existsSync(path.join(dir, "package.json"))) throw err
      }
    } finally {
      fs.rmSync(staging, { recursive: true, force: true })
    }
  }
  for (const [k, v] of Object.entries(spec.env ?? {})) process.env[k] = String(v)
  const previous = process.cwd()
  workdir = fs.mkdtempSync(path.join(os.tmpdir(), "berth-cell-"))
  try {
    process.chdir(workdir)
    const loaded = await load({ dir, options: spec.options, network: spec.network })
    if (spec.inspect) return loaded
    if (spec.event) return await deliver(spec)
    return await call({ name: spec.tool, args: spec.args, ms: spec.ms, agent: spec.agent })
  } finally {
    process.chdir(previous)
    fs.rmSync(workdir, { recursive: true, force: true })
  }
}

const [mode, ...rest] = process.argv.slice(2)
if (mode === "serve") {
  serve()
} else if (mode === "job" || mode === "job-file") {
  const logs = []
  logSink = (level, message) => logs.length < 50 && logs.push({ level, message })
  console.log = (...a) => log("info", ...a)
  console.info = console.log
  console.warn = (...a) => log("warn", ...a)
  console.error = (...a) => log("error", ...a)
  const result = mode === "job-file" ? fileJob(rest[0]) : job(rest[0], rest[1])
  result.then(
    (result) => process.stdout.write(JSON.stringify({ result, logs }) + "\n"),
    (e) => process.stdout.write(JSON.stringify({ error: { message: String(e?.message ?? e).slice(0, 8000) }, logs }) + "\n"),
  ).finally(() => process.exit(0))
} else {
  process.stderr.write("usage: host.mjs serve | job <url> <ticket> | job-file <path>\n")
  process.exit(2)
}
