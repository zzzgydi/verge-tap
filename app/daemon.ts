import { readFile } from "fs/promises";
import { homedir, platform } from "os";
import process, { type ChildProcess } from "process";
import { Client, type Status } from "./api";

const sidecar = "asset:/sidecar/verge-tapd";
const isMac = platform() === "macos";
let owned: { child: ChildProcess; exited: Promise<void> } | undefined;
let attemptedLaunch = false;
let stopping = false;

function status(api: Client) {
  return api.json<Status>("/api/status", AbortSignal.timeout(1000));
}

async function discoverLocal(): Promise<{ api: Client; snapshot: Status }> {
  const home = homedir();
  const root = isMac ? home + "/Library/Application Support"
    : platform() === "windows" ? process.env.APPDATA || home + "/AppData/Roaming"
    : process.env.XDG_CONFIG_HOME || home + "/.config";
  const dir = root + "/verge-tap";
  const runtime: { api_addr: string; pid: number } = JSON.parse(await readFile(dir + "/runtime.json", "utf8"));
  if (!Number.isInteger(runtime.pid) || runtime.pid < 1) throw new Error("守护进程 PID 无效");
  if (isMac) {
    const probe = await process.run("/bin/kill", ["-0", String(runtime.pid)], { timeoutMs: 1000 });
    if (probe.code !== 0) throw new Error("守护进程已退出");
  }
  const credentials: { ui: string } = JSON.parse(await readFile(dir + "/tokens.json", "utf8"));
  const api = new Client(runtime.api_addr, credentials.ui);
  const snapshot = await status(api);
  if (snapshot.pid !== runtime.pid) throw new Error("守护进程 PID 与运行状态不一致");
  return { api, snapshot };
}

export async function connect(current?: Client): Promise<{ api: Client; snapshot: Status }> {
  if (current) return { api: current, snapshot: await status(current) };
  const { env } = process;
  if (env.VERGE_TAP_API && env.VERGE_TAP_TOKEN) {
    const api = new Client(env.VERGE_TAP_API, env.VERGE_TAP_TOKEN);
    return { api, snapshot: await status(api) };
  }
  try {
    return await discoverLocal();
  } catch (error) {
    if (!isMac || attemptedLaunch || stopping) throw error;
    attemptedLaunch = true;
  }

  let child: ChildProcess;
  try {
    child = process.spawn(sidecar, ["--app-managed"]);
  } catch (error) {
    // Development builds do not ship the sidecar and keep polling for make dev.
    if ((error as { code?: string }).code !== "ENOENT") console.error("verge-tapd:", error);
    throw error;
  }
  const exited = new Promise<void>(resolve => {
    child.on("stderr", text => console.info(text.trim()));
    child.on("exit", result => {
      owned = undefined;
      if (!stopping && result.code !== 0) console.error("verge-tapd exited:", result);
      resolve();
    });
  });
  owned = { child, exited };
  const deadline = Date.now() + 8000;
  while (!stopping && owned && Date.now() < deadline) {
    try {
      return await discoverLocal();
    } catch {
      await new Promise<void>(resolve => setTimeout(resolve, 150));
    }
  }
  throw new Error("内置守护进程未就绪");
}

export async function stopSidecar() {
  stopping = true;
  const daemon = owned;
  if (!daemon) return;
  // ChildProcess.kill() escalates after 250 ms, shorter than Go's shutdown window.
  const result = await process.run("/bin/kill", ["-TERM", String(daemon.child.pid)], { timeoutMs: 1000 });
  if (result.code !== 0 && owned === daemon) throw new Error(result.stderr.trim());
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    await Promise.race([
      daemon.exited,
      new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error("内置守护进程退出超时")), 8000); }),
    ]);
  } finally {
    clearTimeout(timer);
  }
}
