import { Clipboard, Text, View, effect, mount, reduceMotion, setColorScheme, signal } from "nsh";
import { DataTable, Input, ResizablePanel, ResizablePanelGroup, TitleBar, type DataTableColumn, type DataTableSort } from "nsh/base";
import { Application, Menu, Window } from "nsh/desktop";
import { connect, stopSidecar } from "./daemon";
import { Client, parseFilter, query, type Detail, type Draft, type Flow, type Page, type Pending, type Preview, type RuleSet, type Settings, type Status } from "./api";
import { FlowDetail, bytes } from "./FlowDetail";
import { RequestSheets } from "./RequestSheets";
import { RulePage } from "./RulePage";
import { SettingsPage } from "./SettingsPage";
import { Action, EmptyState, PageHead, Segments, caption, field, line, numeric } from "./ui";
import { Icon, type IconName } from "./icons";
import { Modal, Notification, Notifications, notifications, type Message } from "./overlays";

const columns: DataTableColumn[] = [
  { key: "id", title: "序号", width: 62, cellClass: numeric },
  { key: "method", title: "方法", width: 64, cellClass: numeric },
  { key: "status", title: "状态", width: 64, cellClass: numeric },
  { key: "badge", title: "规则", width: 40, cellClass: numeric + " text-accent-foreground" },
  { key: "host", title: "域名", width: 112 },
  { key: "path", title: "路径", width: 84, grow: 1 },
  { key: "duration_ms", title: "耗时", width: 84, cellClass: numeric },
  { key: "res_size", title: "大小", width: 76, cellClass: numeric },
];
columns.forEach(column => { column.sortable = column.key !== "badge"; });
const filters = [["", "全部"], ["api", "仅接口"], ["sse", "AI 流式"], ["errors", "仅报错"], ["matched", "已命中规则"]] as const;
const pages = { "流量": "network", "规则": "layers", "设置": "settings" } as const satisfies Record<string, IconName>;
type PageName = keyof typeof pages;
const pageNames = Object.keys(pages) as PageName[];
const flowURL = (flow: Flow) => flow.scheme + "://" + flow.host + flow.path;

function mergeFlows(existing: Flow[], incoming: Flow[]): Flow[] {
  const byId = new Map<number, Flow>();
  for (const item of existing) byId.set(item.id, item);
  for (const item of incoming) {
    const previous = byId.get(item.id);
    if (!previous || item.commit_seq >= previous.commit_seq) byId.set(item.id, item);
  }
  return Array.from(byId.values()).sort((a, b) => b.id - a.id);
}

function App() {
  const client = signal<Client | undefined>(undefined);
  const status = signal<Status | undefined>(undefined);
  const settings = signal<Settings | undefined>(undefined);
  const rules = signal<RuleSet | undefined>(undefined);
  const page = signal<PageName>("流量");
  const message = signal<Message | undefined>(undefined);
  const addressCopied = signal(false);
  const loaded = signal(false);
  const flowLoadError = signal(false);
  const rows = signal<Flow[]>([]);
  const next = signal<number | undefined>(undefined);
  const search = signal("");
  const filterKind = signal("");
  const selected = signal<number | undefined>(undefined);
  const detail = signal<Detail | undefined>(undefined);
  const sort = signal<DataTableSort | null>(null);
  const pageBusy = signal(false);
  const rulesBusy = signal(false);
  const settingsBusy = signal(false);
  const clear = signal(false);
  const refresh = signal(0);
  const pending = signal<Pending[]>([]);
  const interceptOpen = signal(false);
  const compose = signal<Draft | undefined>(undefined);
  const isReplay = signal(false);
  const composeWaiting = signal(false);
  let activeQuery = 0;
  let pendingVersion = 0;
  let requestDetailRefresh: (() => void) | undefined;
  let toastTimer: ReturnType<typeof setTimeout> | undefined;

  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  effect(() => () => { clearTimeout(toastTimer); clearTimeout(copyTimer); });

  function dismissMessage() {
    clearTimeout(toastTimer);
    if (reduceMotion()) { message.set(undefined); return; }
    message.update(current => current && { ...current, phase: "ending" });
    toastTimer = setTimeout(() => message.set(undefined), 150);
  }
  function notify(text: string, error = false) {
    clearTimeout(toastTimer);
    const current = message();
    const phase = (current && current.phase !== "ending") || reduceMotion() ? "present" : "starting";
    message.set({ text, error, phase });
    toastTimer = setTimeout(dismissMessage, error ? 6500 : 2600);
  }
  function showError(value: unknown) { notify(value instanceof Error ? value.message : String(value), true); }
  async function copy(value: string, copied?: () => void) {
    try {
      if (await Clipboard.writeText(value) === "failed") throw new Error("无法写入剪贴板");
      copied?.();
      notify("已复制");
    } catch (e) { showError(e); }
  }
  const requireAPI = () => { const api = client(); if (!api) throw new Error("等待 verge-tapd"); return api; };
  const address = () => status()?.proxy_addr;
  const capturePaused = () => status()?.paused ?? settings()?.paused ?? false;
  const filtered = () => Boolean(search().trim() || filterKind());
  const resetFilters = () => { search.set(""); filterKind.set(""); };
  const currentFilter = () => ({ ...parseFilter(search()), kind: filterKind() });
  const sorted = () => {
    const ordering = sort();
    if (!ordering) return rows();
    const key = ordering.key as keyof Flow;
    const sign = ordering.direction === "ascending" ? 1 : -1;
    return [...rows()].sort((a, b) => {
      const first = a[key], second = b[key];
      return sign * (typeof first === "number" && typeof second === "number" ? first - second : String(first).localeCompare(String(second)));
    });
  };
  const selection = () => { const row = sorted().findIndex(flow => flow.id === selected()); return row < 0 ? null : { row }; };

  effect(() => {
    let canceled = false, polling = false;
    let current: Client | undefined;
    async function poll() {
      if (polling) return;
      polling = true;
      try {
        const { api, snapshot } = await connect(current);
        if (canceled) return;
        if (api !== current) { current = api; client.set(api); }
        status.set(snapshot);
      } catch {
        if (canceled) return;
        if (current) { current = undefined; client.set(undefined); }
        status.set(undefined);
      } finally { polling = false; }
    }
    void poll();
    const interval = setInterval(() => void poll(), 2000);
    return () => { canceled = true; clearInterval(interval); };
  });
  effect(() => {
    const api = client();
    settings.set(undefined); rules.set(undefined); pending.set([]);
    if (!api) return;
    const controller = new AbortController();
    const { signal } = controller;
    void Promise.all([api.json<Settings>("/api/settings", signal), api.json<RuleSet>("/api/rules", signal)]).then(([s, r]) => {
      if (!signal.aborted) { settings.set(s); rules.set(r); }
    }).catch(e => { if (!signal.aborted) showError(e); });
    return () => controller.abort();
  });
  effect(() => { const theme = settings()?.theme; if (theme) setColorScheme(theme); });
  async function readPending(api: Client, signal?: AbortSignal) {
    const version = ++pendingVersion;
    const list = await api.json<Pending[]>("/api/breakpoints/pending", signal);
    if (!signal?.aborted && version === pendingVersion && api === client()) {
      pending.update(old => list.map(item => old.find(previous => previous.id === item.id) ?? item));
      if (list.length && composeWaiting()) interceptOpen.set(true);
    }
  }
  effect(() => {
    const api = client();
    if (!api) return;
    const controller = new AbortController();
    const { signal } = controller;
    void (async () => {
      try { await readPending(api, signal); } catch (e) { if (!signal.aborted) showError(e); }
      while (!signal.aborted) {
        try {
          await api.events(0, { kind: "breakpoints" }, signal, update => {
            if (!signal.aborted && update.kind === "breakpoints") {
              void readPending(api, signal).catch(e => { if (!signal.aborted) showError(e); });
            }
          });
        } catch { if (signal.aborted) return; }
        await new Promise<void>(resolve => setTimeout(resolve, 700));
      }
    })();
    return () => controller.abort();
  });
  effect(() => {
    const api = client(), filter = currentFilter();
    refresh();
    const controller = new AbortController();
    const { signal } = controller;
    activeQuery++;
    next.set(undefined); pageBusy.set(false); loaded.set(false); flowLoadError.set(false);
    if (!api) { rows.set([]); return; }
    const timer = setTimeout(() => void follow(), 140);
    async function follow() {
      if (!api) return;
      try {
        const snapshot = await api.json<Page>("/api/flows?" + query(filter), signal);
        if (signal.aborted) return;
        rows.set(snapshot.flows); next.set(snapshot.next_cursor); loaded.set(true);
        if (!snapshot.flows.some(flow => flow.id === selected())) selected.set(snapshot.flows[0]?.id);
        let after = snapshot.commit_seq;
        while (!signal.aborted) {
          try {
            await api.events(after, filter, signal, update => {
              if (signal.aborted) return;
              if (update.kind === "breakpoints") return;
              if (update.kind === "reset") { refresh.update(n => n + 1); controller.abort(); return; }
              after = update.seq;
              const flow = update.flow;
              if (flow) {
                rows.update(old => mergeFlows(old, [flow]));
                if (selected() === undefined) selected.set(flow.id);
                else if (selected() === flow.id) requestDetailRefresh?.();
              } else if (update.flowId !== undefined && (update.kind === "sse" || update.kind === "ws")) {
                rows.update(old => old.map(item => item.id !== update.flowId || update.seq < item.commit_seq ? item : {
                  ...item, commit_seq: update.seq,
                  ...(update.kind === "sse" ? { sse_event_count: update.total ?? item.sse_event_count } : { ws_frame_count: update.total }),
                }));
                if (selected() === update.flowId) requestDetailRefresh?.();
              }
            });
          } catch { if (signal.aborted) return; }
          await new Promise<void>(resolve => setTimeout(resolve, 700));
        }
      } catch (e) { if (!signal.aborted) { flowLoadError.set(true); showError(e); } }
    }
    return () => { clearTimeout(timer); controller.abort(); };
  });
  effect(() => {
    const api = client(), id = selected();
    requestDetailRefresh = undefined;
    if (!api || !id) { detail.set(undefined); return; }
    const controller = new AbortController();
    let inFlight = false, dirty = false;
    const load = () => {
      if (controller.signal.aborted) return;
      if (inFlight) { dirty = true; return; }
      inFlight = true;
      void api.json<Detail>("/api/flows/" + id, controller.signal)
        .then(flow => { if (!controller.signal.aborted) detail.set(flow); })
        .catch(e => { if (!controller.signal.aborted) showError(e); })
        .finally(() => {
          inFlight = false;
          if (dirty && !controller.signal.aborted) { dirty = false; load(); }
        });
    };
    requestDetailRefresh = load;
    load();
    return () => { requestDetailRefresh = undefined; controller.abort(); };
  });

  async function more() {
    const api = client(), cursor = next();
    if (!api || !cursor || pageBusy()) return;
    const version = activeQuery;
    pageBusy.set(true);
    try {
      const response = await api.json<Page>("/api/flows?" + query({ ...currentFilter(), cursor }));
      if (version !== activeQuery) return;
      rows.update(old => mergeFlows(old, response.flows)); next.set(response.next_cursor);
    } catch (e) { if (version === activeQuery) showError(e); }
    finally { if (version === activeQuery) pageBusy.set(false); }
  }
  async function saveRules(data: RuleSet) {
    if (rulesBusy()) throw new Error("正在保存规则");
    rulesBusy.set(true);
    try { rules.set(await requireAPI().write<RuleSet>("/api/rules", "PUT", data)); notify("规则已生效"); }
    finally { rulesBusy.set(false); }
  }
  async function saveSettings(data: Partial<Settings>) {
    if (settingsBusy()) throw new Error("正在保存设置");
    settingsBusy.set(true);
    try {
      const next = await requireAPI().write<Settings>("/api/settings", "PATCH", data);
      settings.set(next);
      status.update(old => old ? { ...old, ...next.runtime, paused: next.paused } : old);
    } finally { settingsBusy.set(false); }
  }
  async function rotate() {
    settingsBusy.set(true);
    try { settings.set(await requireAPI().write<Settings>("/api/settings/mcp/rotate-token", "POST")); notify("只读令牌已重置"); }
    finally { settingsBusy.set(false); }
  }
  async function replay(flow: Flow) {
    try {
      const api = requireAPI();
      const info = "request_body" in flow ? flow as Detail : await api.json<Detail>("/api/flows/" + flow.id);
      const body: string[] = [];
      const captured = info.request_body;
      if (captured.truncated || captured.captured_size > 131072) throw new Error("请求体超出编辑上限或只保存了部分内容");
      let offset = 0;
      while (offset < captured.captured_size) {
        const preview = await api.json<Preview>("/api/flows/" + flow.id + "/body?" + query({ side: "request", limit: 131072, offset }));
        if (preview.encoding !== "utf-8" || preview.next_offset <= offset) throw new Error("无法在编辑器中重放这条请求的正文");
        body.push(preview.data); offset = preview.next_offset;
      }
      isReplay.set(true); compose.set({ method: flow.method, url: flowURL(flow), headers: info.request_headers, body: body.join("") });
    } catch (e) { showError(e); }
  }
  async function send(draft: Draft) {
    const api = requireAPI();
    composeWaiting.set(true);
    compose.set(undefined);
    try {
      const reply = await api.write<{ flow_id: number }>("/api/compose", "POST", draft);
      resetFilters(); selected.set(reply.flow_id); refresh.update(n => n + 1);
      notify("请求已保存 #" + reply.flow_id);
    } catch (e) {
      showError(e);
      compose.set(draft);
    } finally { composeWaiting.set(false); }
  }
  async function decide(id: string, abort: boolean, draft?: Draft) {
    const api = requireAPI();
    await api.write("/api/breakpoints/pending/" + id + (abort ? "/abort" : "/resume"), "POST", draft);
    pending.update(old => old.filter(item => item.id !== id));
    if (!pending().length) interceptOpen.set(false);
  }
  function rowMenu(row: number | undefined, x: number, y: number) {
    const flow = row === undefined ? undefined : sorted()[row];
    if (!flow) return;
    const target = flowURL(flow);
    const addBreak = (stage: "request" | "response") => {
      const state = rules();
      if (!state) return;
      const pattern = "$" + target;
      const existing = state.breakpoints.find(item => item.pattern === pattern && item.stage === stage);
      const next = existing ? state.breakpoints.map(item => item.id === existing.id ? { ...item, enabled: true } : item) : [...state.breakpoints, { id: Date.now().toString(36) + Math.random().toString(36).slice(2), pattern, stage, enabled: true }];
      void saveRules({ ...state, breakpoints: next }).catch(showError);
    };
    void Menu.popup([
      { label: "复制链接", onSelect: () => void copy(target) },
      { label: "复制 cURL", onSelect: async () => { try { await copy(await (await requireAPI().request("/api/flows/" + flow.id + "/curl")).text()); } catch (e) { showError(e); } } },
      { label: "编辑并重发", onSelect: () => void replay(flow) },
      { label: "设为请求断点", onSelect: () => addBreak("request") },
      { label: "设为响应断点", onSelect: () => addBreak("response") },
      { label: "加入直通域名", onSelect: () => {
        const host = flow.host.startsWith("[") ? flow.host.slice(1, flow.host.indexOf("]")) : flow.host.replace(/:\d+$/, "");
        void saveSettings({ bypass_hosts: [...settings()?.bypass_hosts ?? [], host] }).then(() => notify("已加入直通域名")).catch(showError);
      } },
    ], { x, y });
  }
  async function clearFlows() {
    try { await requireAPI().write("/api/flows/clear", "POST"); clear.set(false); selected.set(undefined); refresh.update(n => n + 1); }
    catch (e) { showError(e); }
  }
  function copyAddress() {
    const current = address();
    if (!current) return;
    void copy(current, () => {
      clearTimeout(copyTimer);
      addressCopied.set(true);
      copyTimer = setTimeout(() => addressCopied.set(false), 1800);
    });
  }
  const captureLabel = () => !status() ? "代理未连接" : capturePaused() ? "抓包已暂停" : "正在抓包";
  const captureTone = () => !status() ? "muted-foreground" : capturePaused() ? "tap-warning" : "tap-green";
  function toggleCapture() { void saveSettings({ paused: !capturePaused() }).catch(showError); }
  function startRequest() {
    isReplay.set(false);
    compose.set({ method: "GET", url: "", headers: {}, body: "" });
  }
  const signalPulse = signal(0);
  effect(() => {
    if (status()) signalPulse.update(count => count + 1);
  });
  const toasts = notifications(message, dismissMessage);
  return <Notifications.Provider value={toasts}><View class="flex-1 flex-row bg-tap-frame text-foreground">
    <View class="w-[184px] shrink-0">
      <TitleBar testID="window-drag" class="h-[38px] shrink-0" />
      <View class="flex-1 min-h-0 px-3 pb-2 pt-1 gap-1">
        {pageNames.map(item => <Action label={item} icon={pages[item]} nav quiet active={item === page()} onPress={() => page.set(item)} />)}
        <View class="flex-1" desktop={{ windowDrag: true }} />
        <View class="rounded-xl bg-muted/65 p-1.5 gap-1" testID="proxy-card" onMouseEnter={() => signalPulse.update(count => count + 1)}>
          <View class="self-start flex-row items-center gap-1.5 rounded-full px-2 py-1 bg-tap-raised/65">
            <Icon name="signal-high" tone={captureTone()} trigger={signalPulse()} /><Text class={"text-xs font-medium text-" + captureTone()}>{captureLabel()}</Text>
          </View>
          <View class="flex-row items-center gap-0.5 pl-1.5">
            <Text class="font-mono text-[11px] flex-1 text-foreground truncate">{address() ?? "等待代理启动"}</Text>
            <Action label={addressCopied() ? "已复制代理地址" : "复制代理地址"} icon={addressCopied() ? "check" : "copy"} iconOnly quiet disabled={!address()} onPress={copyAddress} testID="copy-proxy" />
          </View>
        </View>
      </View>
    </View>
    <View class="flex-1 min-w-0 pr-2 pb-2">
      <View testID="window-top-drag" desktop={{ windowDrag: true }} class="h-2 shrink-0" />
      <View testID="workspace" class="flex-1 min-w-0 min-h-0 rounded-xl border border-border bg-background shadow-sm overflow-hidden">
        {page() === "流量" ? <View class="flex-1 min-h-0">
          <PageHead title="流量">
            {pending().length > 0 && <Action label={"待处理断点 " + pending().length} icon="locate-fixed" warning testID="open-breakpoints" onPress={() => interceptOpen.set(true)} />}
            <Action label={capturePaused() ? "开始抓包" : "暂停抓包"} icon={capturePaused() ? "play" : "pause"} disabled={!status() || settingsBusy()} onPress={toggleCapture} />
            <Action label="新建请求" icon="plus" primary disabled={!status() || capturePaused() || composeWaiting()} onPress={startRequest} />
          </PageHead>
          <View class={line + " shrink-0 border-b border-border px-5 py-2"}>
            <Segments>{filters.map(([id, label]) => <Action label={label} segment active={id === filterKind()} onPress={() => filterKind.set(id)} />)}</Segments>
            <View class={line + " pl-2 flex-1 min-w-[160px] rounded-md border border-input bg-tap-well focus-within:border-primary transition-colors duration-150"}>
              <Icon name="search" />
              <Input accessibilityLabel="搜索流量" class="flex-1 min-h-8 pr-2 text-sm text-foreground placeholder:text-muted-foreground" placeholder="搜索域名、路径或状态码" value={search()} onChange={e => search.set(e.value)} />
            </View>
            <Action label="清空抓包记录" icon="trash" iconOnly quiet disabled={!status()} onPress={() => clear.set(true)} />
          </View>
          {rows().length === 0 ? <EmptyState testID="traffic-empty" icon={filtered() ? "search" : "inbox"}
            title={!status() ? "代理未连接" : flowLoadError() ? "无法读取流量" : !loaded() ? "正在读取流量" : filtered() ? "没有匹配的请求" : capturePaused() ? "抓包已暂停" : "还没有抓到请求"}
            detail={!status() ? "启动 verge-tapd 后，这里会自动连接" : flowLoadError() ? "请重试加载已保存的请求" : !loaded() ? "正在读取已保存的请求" : filtered() ? "试试清除筛选条件" : capturePaused() ? "开始抓包后，新请求会出现在这里" : "将测试设备或浏览器的 HTTP 和 HTTPS 代理指向本机"}
            action={status() && flowLoadError() ? <Action label="重新加载" icon="rotate-cw" primary onPress={() => refresh.update(n => n + 1)} /> : status() && loaded() ? filtered() ? <Action label="清除筛选" icon="x" primary onPress={resetFilters} /> : capturePaused() ? <Action label="开始抓包" icon="play" primary disabled={settingsBusy()} onPress={toggleCapture} /> : <Action label="复制代理地址" icon="copy" primary disabled={!address()} onPress={copyAddress} /> : undefined} /> :
            <ResizablePanelGroup class="flex-1 min-h-0" handleClass="bg-border group-hover:bg-primary group-active:bg-primary group-focus-visible:bg-primary transition-colors duration-150" handleAccessibilityLabel="调整列表和详情宽度">
              <ResizablePanel size={600} minSize={320} class="min-w-0">
                <DataTable testID="flows" accessibilityLabel="流量列表" class="flex-1" columns={columns} rowHeight={32} headerHeight={32} fontSize={12} columnSelectable={false}
                  classes={{ header: "bg-tap-well border-b border-border", headerCell: "px-1.5 text-muted-foreground text-xs", cell: "px-2", row: "border-b border-border", rowHover: "bg-tap-hover", rowSelected: "bg-accent" }}
                  cellClasses={sorted().flatMap((flow, row) => flow.status >= 400 ? [{ row, column: 2, class: "text-tap-danger" }] : [])}
                  data={sorted().map(flow => ({ ...flow, status: flow.status || "—", duration_ms: flow.duration_ms + " ms", res_size: bytes(flow.res_size), badge: flow.matched_rules?.length || "" }))}
                  selection={selection()} onSelectionChange={e => { const row = e.selection?.row; if (typeof row === "number") selected.set(sorted()[row]?.id); }}
                  onRowPress={e => selected.set(sorted()[e.row]?.id)} sort={sort()} onSortChange={e => sort.set(e.sort)} onContextMenu={e => rowMenu(e.row ?? undefined, e.x, e.y)} />
                <View class={line + " min-h-9 justify-between border-t border-border px-3"}>
                  <Text class={caption}>已显示 <Text class={numeric}>{rows().length}</Text> 条{status()?.dropped_flows ? "，跳过 " + status()?.dropped_flows + " 条" : ""}</Text>
                  {next() && <Action label="加载更早的请求" icon="arrow-down" quiet disabled={pageBusy()} onPress={() => void more()} />}
                </View>
              </ResizablePanel>
              <ResizablePanel size={440} minSize={280} class="min-w-0"><FlowDetail api={client()} flow={detail()?.id === selected() ? detail() : undefined} selected={selected()} onReplay={flow => void replay(flow)} /></ResizablePanel>
            </ResizablePanelGroup>}
        </View> : page() === "规则" ? <RulePage data={rules()} save={saveRules} busy={rulesBusy()} failure={showError} /> : <SettingsPage api={client()} data={settings()} save={saveSettings} rotate={rotate} copy={value => void copy(value)} busy={settingsBusy()} failure={showError} />}
      </View>
    </View>
    <RequestSheets compose={compose()} isReplay={isReplay()} pending={pending()} interceptOpen={interceptOpen()} send={send} decide={decide}
      closeCompose={() => compose.set(undefined)} closeBreaks={() => interceptOpen.set(false)} />
    <Modal testID="clear-flows" open={clear()} title="清空抓包记录" icon="trash" danger close={() => clear.set(false)}
      footer={<><Action label="取消" onPress={() => clear.set(false)} /><Action label="清空记录" icon="trash" danger onPress={() => void clearFlows()} /></>}>
      <Text class="text-sm text-muted-foreground">已保存的请求与正文将被删除。</Text>
    </Modal>
    <Notification />
  </View></Notifications.Provider>;
}

let quitting = false;
async function quit() {
  if (quitting) return;
  quitting = true;
  try {
    await stopSidecar();
  } catch (error) {
    console.error(error);
  } finally {
    Application.quit();
  }
}

mount(() => {
  Application.on("quitRequest", () => void quit());
  Application.setQuitRequestOptions({ system: true });
  return <Window id="main" title="Verge Tap" defaultSize={{ width: 1220, height: 760 }} minSize={{ width: 960, height: 640 }}
    closeOnPress={false} onClosePress={() => void quit()} titleBar={{ style: "hidden", height: 38, controls: "system" }}><App /></Window>;
});
