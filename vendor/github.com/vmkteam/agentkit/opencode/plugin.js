// A plugin of opencode that asks commands of the program that wrote it: the
// evaluate command decides on each call of a tool, the mcp command names MCP
// servers. Both run without a shell in the directory of the project, with the
// environment of the opencode service and the plugin's env over it. A
// command that fails, says nothing or runs out of time changes nothing:
// opencode decides as it would without the plugin. The plugin's own file is
// not for the agent to edit: the plugin denies that itself. The evaluate
// command gets the call with the names of the MCP servers of the directory,
// mcpServers.
import { execFile } from "node:child_process"
import { readFileSync, realpathSync } from "node:fs"
import { resolve } from "node:path"
import { fileURLToPath } from "node:url"

const PLUGIN = {}
const EFFECTS = new Set(["allow", "ask", "deny"])
const SELF = fileURLToPath(import.meta.url)

// settings are the plugin's as its file has them now. A running service keeps
// the module it loaded first from a path, and only sets it up again when the
// file changes: the settings written since are read here.
function settings() {
  const prefix = "const PLUGIN = "
  try {
    const src = readFileSync(SELF, "utf8")
    const line = src.split("\n").find((l) => l.startsWith(prefix))
    if (line) return JSON.parse(line.slice(prefix.length))
  } catch {}
  return PLUGIN
}

// run is what the command argv prints given input on stdin, as JSON: null
// when it fails or prints something else. The timer is the plugin's own: the
// timeout of execFile only signals, and then waits for the command to end and
// its output to close — for good, when the command does not end on SIGTERM or
// a child of it keeps the output.
function run(cfg, argv, input, cwd) {
  return new Promise((resolve) => {
    let child
    const timer = setTimeout(() => {
      child?.kill("SIGKILL")
      child?.stdout?.destroy()
      child?.stderr?.destroy()
      done(new Error(`no answer in ${cfg.timeout} ms`))
    }, cfg.timeout)
    const done = (err, stdout) => {
      clearTimeout(timer)
      // A command that cannot start or ends badly says so once for its
      // settings, in the log of the service: the person may not see its
      // decisions missing otherwise.
      if (err && !cfg.warned) {
        cfg.warned = true
        console.error(`${cfg.id}: ${argv[0]}: ${err.message}`)
      }
      resolve(err ? null : parse(stdout))
    }
    try {
      const env = { ...process.env, ...cfg.env }
      child = execFile(argv[0], argv.slice(1), { cwd, env, maxBuffer: 1 << 20, killSignal: "SIGKILL" }, done)
    } catch (err) {
      done(err)
      return
    }
    child.stdin?.on("error", () => {}) // the command left without reading: the callback decides
    child.stdin?.end(input)
  })
}

// real is path with its links resolved, as the service names the project
// and its files; a path that is not there yet stays as it is.
function real(path) {
  try {
    return realpathSync.native(path)
  } catch {
    return path
  }
}

// editsSelf tells a call that edits the plugin's own file, its resources
// relative to the directory dir: a changed file is set up again with the
// settings in it.
function editsSelf(e, dir) {
  if (e.action !== "edit" || !Array.isArray(e.resources)) return false
  const self = real(SELF)
  return e.resources.some((r) => typeof r === "string" && real(resolve(dir ?? "", r)) === self)
}

// LIST_TIMEOUT is how long the service has to tell its MCP servers, in ms:
// it asks itself, and a call of a tool waits for the answer.
const LIST_TIMEOUT = 1000

// mcpServers are the names of the MCP servers of the directory as the
// service has them now, of the config and of every plugin: the command tells
// an MCP tool, <server>_<tool>, by them. opencode 2.5.1 answers as its API
// does, {data: [{name, status}]}; null when it does not tell in time.
async function mcpServers(ctx) {
  let timer
  try {
    const late = new Promise((resolve) => (timer = setTimeout(resolve, LIST_TIMEOUT)))
    const out = await Promise.race([ctx.mcp.list(), late])
    const list = Array.isArray(out) ? out : out?.data
    if (Array.isArray(list)) return list.map((s) => s?.name).filter((n) => typeof n === "string")
  } catch {
  } finally {
    clearTimeout(timer)
  }
  return null
}

function parse(out) {
  try {
    return JSON.parse(out)
  } catch {
    return null
  }
}

export default {
  id: PLUGIN.id,
  setup: async (ctx) => {
    const cfg = settings()
    const dir = ctx.location?.directory

    // The hook is there without an evaluate command too: an edit of the file
    // could give the plugin one.
    await ctx.permission.hook("evaluate", async (e) => {
      if (e.effect === "deny") return // a deny of opencode stays
      if (editsSelf(e, dir)) {
        e.effect = "deny"
        e.message = `${cfg.id}: the plugin's own file is not for the agent to change`
        return
      }
      if (!cfg.evaluate) return
      // The call goes as opencode passed it, mcpServers added to a copy: e
      // stays the service's.
      const input = JSON.parse(JSON.stringify(e))
      const servers = await mcpServers(ctx)
      if (servers) input.mcpServers = servers
      const out = await run(cfg, cfg.evaluate, JSON.stringify(input), dir)
      if (EFFECTS.has(out?.effect)) {
        e.effect = out.effect
        if (typeof out.message === "string") e.message = out.message
      }
    })

    if (cfg.mcp) {
      const servers = await run(cfg, cfg.mcp, "", dir)
      if (servers && typeof servers === "object") {
        // opencode 2.5.1 does not await the transform: a server set after
        // an await in it is not the service's.
        await ctx.mcp.transform((all) => {
          for (const [name, s] of Object.entries(servers)) {
            if (typeof s?.url !== "string" || !s.url) continue
            all.set(name, { type: "remote", url: s.url, headers: s.headers ?? {}, oauth: false, codemode: false })
          }
        })
      }
    }
  },
}
