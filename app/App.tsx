import { Clipboard, Scroll, Text, View, effect, mount, signal } from "nsh";
import { Button, DataTable, Dialog, Input, ResizablePanel, ResizablePanelGroup, type DataTableColumn } from "nsh/base";
import { Menu, Window } from "nsh/desktop";
import { Client, discover, parseFilter, query, type Detail, type Flow, type Page, type Preview, type Status } from "./api";

const columns: DataTableColumn[] = [
  { key: "id", title: "序号", width: 58, align: "end" },
  { key: "method", title: "方法", width: 78 },
  { key: "status", title: "状态", width: 62, align: "end" },
  { key: "host", title: "域名", width: 158 },
  { key: "path", title: "路径", width: 240 },
  { key: "type", title: "类型", width: 100 },
  { key: "size", title: "响应大小", width: 88, align: "end" },
  { key: "time", title: "耗时", width: 76, align: "end" },
];
const tabs = ["概览", "请求头", "响应头", "请求体", "响应体", "SSE 事件"] as const;
type Tab = typeof tabs[number];
const button = "px-3 py-1.5 rounded-md bg-muted hover:bg-accent active:opacity-70 transition duration-150";
const caption = "text-xs text-muted-foreground";

function bytes(n: number): string {
  if (n < 1024) return n + " B";
  if (n < 1048576) return (n / 1024).toFixed(1) + " KB";
  return (n / 1048576).toFixed(1) + " MB";
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function HeaderRows(props: { headers?: Record<string, string[]>; trailers?: Record<string, string[]> }) {
  return <View class="gap-3">
    {Object.entries(props.headers ?? {}).flatMap(([name, values]) => values.map(value =>
      <View class="gap-1"><Text class={caption}>{name}</Text><Text>{value}</Text></View>))}
    {Object.entries(props.trailers ?? {}).flatMap(([name, values]) => values.map(value =>
      <View class="gap-1"><Text class={caption}>{name}（尾部字段）</Text><Text>{value}</Text></View>))}
    {!Object.keys(props.headers ?? {}).length && !Object.keys(props.trailers ?? {}).length && <Text class={caption}>没有记录到头字段</Text>}
  </View>;
}

function App() {
  const client = signal<Client | undefined>(undefined);
  const status = signal<Status | undefined>(undefined);
  const connection = signal("正在连接");
  const error = signal("");
  const rows = signal<Flow[]>([]);
  const next = signal<number | undefined>(undefined);
  const filterText = signal("");
  const applied = signal("");
  const selected = signal<number | undefined>(undefined);
  const detail = signal<Detail | undefined>(undefined);
  const tab = signal<Tab>("概览");
  const body = signal<Preview | undefined>(undefined);
  const bodyBusy = signal(false);
  const pageBusy = signal(false);
  const trust = signal(false);
  const clear = signal(false);
  const refresh = signal(0);
  let activeQuery = 0;
  let bodyVersion = 0;
  const tableSelection = () => {
    const id = selected();
    const row = id === undefined ? -1 : rows().findIndex(flow => flow.id === id);
    return row < 0 ? null : { row };
  };

  effect(() => {
    let canceled = false;
    let current: Client | undefined;
    const poll = async () => {
      try {
        const found = current ?? await discover();
        const snapshot = await found.json<Status>("/api/status");
        if (canceled) return;
        current = found;
        client.set(found);
        status.set(snapshot);
        connection.set("已连接");
      } catch {
        if (canceled) return;
        current = undefined;
        client.set(undefined);
        status.set(undefined);
        connection.set("等待 verge-tapd");
      }
    };
    void poll();
    const timer = setInterval(() => void poll(), 2000);
    return () => { canceled = true; clearInterval(timer); };
  });

  effect(() => {
    const api = client();
    const filter = parseFilter(applied());
    refresh();
    const controller = new AbortController();
    const signal = controller.signal;
    activeQuery++;
    rows.set([]);
    next.set(undefined);
    pageBusy.set(false);
    if (!api) return;
    const follow = async () => {
      try {
        const snapshot = await api.json<Page>("/api/flows?" + query(filter), signal);
        if (signal.aborted) return;
        rows.set(snapshot.flows);
        next.set(snapshot.next_cursor);
        error.set("");
        let after = snapshot.commit_seq;
        while (!signal.aborted) {
          try {
            await api.events(after, filter, signal, update => {
              if (signal.aborted) return;
              if (update.kind === "reset") { selected.set(undefined); refresh.update(n => n + 1); controller.abort(); return; }
              after = update.seq;
              if (update.flow) {
                const flow = update.flow;
                rows.update(previous => previous.some(item => item.id === flow.id) ? previous : [flow, ...previous]);
              }
            });
          } catch { if (signal.aborted) return; }
          await new Promise<void>(resolve => setTimeout(resolve, 750));
        }
      } catch (e) { if (!signal.aborted) error.set(message(e)); }
    };
    void follow();
    return () => controller.abort();
  });

  effect(() => {
    const api = client();
    const id = selected();
    const controller = new AbortController();
    detail.set(undefined);
    if (api && id) void api.json<Detail>("/api/flows/" + id, controller.signal).then(f => {
      if (!controller.signal.aborted) detail.set(f);
    }).catch(e => { if (!controller.signal.aborted) error.set(message(e)); });
    return () => controller.abort();
  });

  async function loadBody(api: Client, id: number, side: string, offset: number, version: number) {
    bodyBusy.set(true);
    try {
      const preview = await api.json<Preview>("/api/flows/" + id + "/body?" + query({ side, offset, limit: 32768, decode: "true" }));
      if (bodyVersion === version) body.set(preview);
    } catch (e) { if (bodyVersion === version) error.set(message(e)); }
    finally { if (bodyVersion === version) bodyBusy.set(false); }
  }

  effect(() => {
    const api = client();
    const id = selected();
    const active = tab();
    bodyVersion++;
    body.set(undefined);
    bodyBusy.set(false);
    if (api && id && (active === "请求体" || active === "响应体")) {
      void loadBody(api, id, active === "请求体" ? "request" : "response", 0, bodyVersion);
    }
  });

  async function more() {
    const api = client();
    const cursor = next();
    if (!api || !cursor || pageBusy()) return;
    const generation = activeQuery;
    pageBusy.set(true);
    try {
      const page = await api.json<Page>("/api/flows?" + query({ ...parseFilter(applied()), cursor }));
      if (activeQuery !== generation) return;
      rows.update(previous => [...previous, ...page.flows]);
      next.set(page.next_cursor);
    } catch (e) { if (activeQuery === generation) error.set(message(e)); }
    finally { if (activeQuery === generation) pageBusy.set(false); }
  }

  async function copy(text: string) {
    try { if (await Clipboard.writeText(text) === "failed") error.set("无法写入剪贴板"); }
    catch (e) { error.set(message(e)); }
  }

  function rowMenu(row: number | undefined, x: number, y: number) {
    if (row === undefined) return;
    const f = rows()[row];
    if (!f) return;
    void Menu.popup([
      { label: "复制 URL", onSelect: () => void copy(f.scheme + "://" + f.host + f.path) },
      { label: "复制 cURL", onSelect: async () => {
        try {
          const api = client();
          if (api) await copy(await (await api.request("/api/flows/" + f.id + "/curl")).text());
        } catch (e) { error.set(message(e)); }
      } },
    ], { x, y });
  }

  async function confirmClear() {
    try {
      const api = client();
      if (!api) return;
      await api.request("/api/flows/clear", undefined, "POST");
      clear.set(false);
      selected.set(undefined);
      refresh.update(n => n + 1);
    } catch (e) { error.set(message(e)); }
  }

  function selectRow(index: number) {
    selected.set(rows()[index]?.id);
    tab.set("概览");
  }

  function bodyPanel(f: Detail) {
    const p = body();
    const api = client();
    return <View class="gap-3">
      <Text class={caption}>{bodyBusy() ? "正在读取正文" : p?.data ? (p.encoding === "base64" ? "Base64 预览" : "正文预览") : "没有可显示的正文"}</Text>
      {p?.truncated && <Text class="text-xs text-amber-600">只保存了部分正文</Text>}
      {p?.decode_error && <Text class={caption}>压缩数据不完整，已显示可解码的部分</Text>}
      {Boolean(p?.data) && <Text class="font-mono text-xs">{p?.data.match(/[\s\S]{1,180}/gu)?.join("\n")}</Text>}
      {p?.has_more && api && <Button class={button} disabled={bodyBusy()} onPress={() => void loadBody(api, f.id, tab() === "请求体" ? "request" : "response", p.next_offset, bodyVersion)}><Text>读取下一段</Text></Button>}
    </View>;
  }

  function details() {
    const f = detail();
    if (!f) return <Text class={caption}>{selected() ? "正在读取请求" : "选择一条请求查看详情"}</Text>;
    switch (tab()) {
      case "请求头": return <HeaderRows headers={f.request_headers} trailers={f.request_trailers} />;
      case "响应头": return <HeaderRows headers={f.response_headers} trailers={f.response_trailers} />;
      case "请求体": case "响应体": return bodyPanel(f);
      case "SSE 事件": return <View class="gap-3">
        <Text class={caption}>{f.is_sse ? "记录了 " + f.sse_event_count + " 个事件" : "这条响应没有 SSE 事件"}</Text>
        {(f.sse_events ?? []).map(item => <View class="gap-1 border-b border-border pb-2">
          <Text class={caption}>{item.offset_ms} ms　{item.event}{item.id ? "　" + item.id : ""}</Text><Text>{item.data}</Text>
        </View>)}
      </View>;
      default: return <View class="gap-3">
        <Text class="text-base font-semibold">{f.method} {f.scheme}://{f.host}{f.path}</Text>
        <Text>{f.status}　{f.protocol}{f.upstream_protocol ? " → " + f.upstream_protocol : ""}</Text>
        <Text class={caption}>收到响应头 {f.headers_ms} ms　总耗时 {f.duration_ms} ms</Text>
        <Text class={caption}>请求 {bytes(f.req_size)}　响应 {bytes(f.res_size)}　{f.created_at}</Text>
        {Boolean(f.error) && <Text class="text-red-600">{f.error}</Text>}
      </View>;
    }
  }

  return <View class="flex-1 bg-background">
    <View class="flex-row items-center gap-2 border-b border-border px-4 py-3">
      <Button class={button} disabled={!status()} onPress={() => { const address = status()?.proxy_addr; if (address) void copy("http://" + address); }}><Text>{status()?.proxy_addr ?? "代理地址"}{status() ? "  复制" : ""}</Text></Button>
      <Text class={status() ? "text-xs text-emerald-600" : caption}>{connection()}</Text>
      {status() && <Text class={caption}>{status()?.upstream_kind === "verge" ? "上游 Verge" : status()?.upstream ? "自定义上游" : status()?.verge_state !== "unavailable" ? "直接连接（检测到 Verge）" : "直接连接"}</Text>}
      <Input class="flex-1 border border-border rounded-md px-3 py-1.5 text-sm text-foreground" placeholder="搜索域名或路径，支持 method:GET 和 status:200" value={filterText()} onChange={e => filterText.set(e.value)} onSubmit={() => applied.set(filterText())} />
      <Button class={button} onPress={() => applied.set(filterText())}><Text>搜索</Text></Button>
      <Button class={button} disabled={!status()} onPress={() => trust.set(true)}><Text>CA 证书</Text></Button>
      <Button class={button} disabled={!status()} onPress={() => clear.set(true)}><Text>清空</Text></Button>
    </View>
    {Boolean(error()) && <Button class="px-4 py-1" onPress={() => error.set("")}><Text class="text-xs text-red-600">{error()}　关闭</Text></Button>}
    <ResizablePanelGroup class="flex-1" axis="vertical" handleClass="bg-border group-hover:bg-primary transition duration-150">
      <ResizablePanel size={350} minSize={140}>
        <DataTable testID="flows" columns={columns} data={rows().map(f => ({ ...f, type: f.is_sse ? "SSE" : f.content_type.split(";", 1)[0], size: bytes(f.res_size), time: f.duration_ms + " ms" }))}
          class="flex-1" selection={tableSelection()} rowHeight={28} headerHeight={30} onRowPress={e => selectRow(e.row)} onRowActivate={e => selectRow(e.row)} onContextMenu={e => rowMenu(e.row ?? undefined, e.x, e.y)} />
        <View class="flex-row items-center justify-between border-t border-border px-4 py-1">
          <Text class={caption}>已显示 {rows().length} 条{status()?.dropped_flows ? "　跳过 " + status()?.dropped_flows + " 条" : ""}</Text>
          {next() && <Button class={button} disabled={pageBusy()} onPress={() => void more()}><Text>加载更早的请求</Text></Button>}
        </View>
      </ResizablePanel>
      <ResizablePanel minSize={125}>
        <View class="flex-row items-center gap-1 border-b border-border px-3 py-1">
          {tabs.map(item => <Button class={tab() === item ? button : "px-3 py-1.5 rounded-md hover:bg-muted transition duration-150"} onPress={() => tab.set(item)}><Text class="text-sm">{item}</Text></Button>)}
        </View>
        <Scroll class="flex-1"><View class="p-4" selectable>{details()}</View></Scroll>
      </ResizablePanel>
    </ResizablePanelGroup>
    <Dialog open={trust()} onOpenChange={e => trust.set(e.open)} animation="fade" accessibilityLabel="信任 CA 证书" class="bg-background rounded-lg">
      <View class="p-6 gap-3 w-[520px]" selectable><Text class="text-lg font-semibold">信任 CA 证书</Text>
        <Text>在要抓包的浏览器或系统里导入下面的证书。macOS 可在「钥匙串访问」中导入，再打开证书的「信任」设置。</Text>
        <Text class="font-mono text-sm">{status()?.ca_cert_path ?? ""}</Text>
        <Button class={button} onPress={() => void copy(status()?.ca_cert_path ?? "")}><Text>复制证书路径</Text></Button>
        <Button class={button} onPress={() => trust.set(false)}><Text>关闭</Text></Button>
      </View>
    </Dialog>
    <Dialog open={clear()} onOpenChange={e => clear.set(e.open)} animation="fade" accessibilityLabel="清空抓包记录" class="bg-background rounded-lg">
      <View class="p-6 gap-3 w-[380px]"><Text class="text-lg font-semibold">清空抓包记录</Text>
        <Text>删除当前保存的请求和正文。之后的请求会继续记录。</Text>
        <View class="flex-row justify-end gap-2">
          <Button class={button} onPress={() => clear.set(false)}><Text>取消</Text></Button>
          <Button class={button} onPress={() => void confirmClear()}><Text class="text-red-600">清空记录</Text></Button>
        </View>
      </View>
    </Dialog>
  </View>;
}

mount(() => <Window id="main" title="Verge Tap" defaultSize={{ width: 1170, height: 760 }}><App /></Window>);
