import { Scroll, Text, View, effect, signal } from "nsh";
import type { Client, Detail, Headers, Preview } from "./api";
import { query } from "./api";
import { Action, Segments, caption, line, numeric } from "./ui";

const tabs = ["概览", "请求头", "响应头", "请求体", "响应体", "AI 流式"] as const;
type Tab = typeof tabs[number];

export function bytes(n: number): string {
  if (n < 1024) return n + " B";
  if (n < 1048576) return (n / 1024).toFixed(1) + " KB";
  return (n / 1048576).toFixed(1) + " MB";
}

function HeaderRows(props: { headers?: Headers; trailers?: Headers }) {
  const rows = [...Object.entries(props.headers ?? {}), ...Object.entries(props.trailers ?? {}).map(([key, value]) => [key + "（尾部字段）", value] as const)];
  return rows.length ? <View class="gap-2">{rows.flatMap(([key, values]) => values.map(value => <View class="gap-1 border-b border-border pb-2"><Text class={caption}>{key}</Text><Text class="text-sm font-mono">{value}</Text></View>))}</View> : <Text class={caption}>没有记录到头字段</Text>;
}

function safeWrap(value: string) {
  return value.split("\n").map(row => row.match(/[\s\S]{1,96}/gu)?.join("\n") ?? "").join("\n");
}

function pretty(value: string) {
  try {
    const parsed = JSON.parse(value);
    const stack = [{ node: parsed, depth: 0 }];
    while (stack.length) {
      const { node, depth } = stack.pop()!;
      if (node === null || typeof node !== "object") continue;
      if (depth >= 16) return value;
      for (const child of Object.values(node)) stack.push({ node: child, depth: depth + 1 });
    }
    const formatted = JSON.stringify(parsed, null, 2);
    return formatted.length > 32768 ? value : formatted;
  } catch { return value; }
}

function delta(raw: string) {
  if (raw === "[DONE]") return "";
  try {
    const data = JSON.parse(raw);
    const value = data.choices?.[0]?.delta?.content ?? data.delta?.text ?? (data.type === "response.output_text.delta" ? data.delta : undefined) ?? data.message?.content ?? data.response;
    return typeof value === "string" ? value : typeof data === "string" ? data : "";
  } catch { return raw.trimStart().startsWith("{") ? "" : raw; }
}

function observations(flow: Detail) {
  const times: [string, number | undefined][] = [
    ["上游响应头", flow.timing?.upstream_headers_at_ms],
    ["响应头就绪", flow.headers_ms],
    ["规则延迟", flow.timing?.rule_delay_ms],
    ["上游正文首字节", flow.timing?.first_body_byte_ms],
    ["首次写入下游", flow.timing?.first_downstream_write_at_ms],
    ["首次刷新下游", flow.timing?.first_downstream_flush_at_ms],
    ["首条 SSE 注释", flow.stream_progress?.first_sse_comment_ms],
    ["首个 SSE 事件", flow.stream_progress?.first_sse_event_ms],
    ["最近进展", flow.stream_progress?.last_activity_ms],
    ["总耗时", flow.capture_active ? undefined : flow.duration_ms],
  ];
  return times.filter((entry): entry is [string, number] => entry[1] !== undefined);
}

export function FlowDetail(props: { api?: Client; flow?: Detail; selected?: number; onReplay: (flow: Detail) => void }) {
  const tab = signal<Tab>("概览");
  const offset = signal(0);
  const body = signal<Preview | undefined>(undefined);
  const busy = signal(false);
  const error = signal("");
  const timeline = signal(false);
  const raw = signal(false);
  let lastID: number | undefined;

  effect(() => {
    const id = props.selected;
    if (id !== lastID) { lastID = id; tab.set("概览"); offset.set(0); timeline.set(false); raw.set(false); }
  });
  effect(() => {
    const api = props.api, id = props.selected, panel = tab(), start = offset();
    body.set(undefined); error.set(""); busy.set(false);
    if (!api || !id || panel !== "请求体" && panel !== "响应体") return;
    const controller = new AbortController();
    busy.set(true);
    void api.json<Preview>("/api/flows/" + id + "/body?" + query({ side: panel === "请求体" ? "request" : "response", offset: start, limit: 16384, decode: "true" }), controller.signal).then(next => {
      if (!controller.signal.aborted) body.set(next);
    }).catch(e => { if (!controller.signal.aborted) error.set(String(e)); }).finally(() => { if (!controller.signal.aborted) busy.set(false); });
    return () => controller.abort();
  });
  function content(flow: Detail) {
    switch (tab()) {
      case "请求头": return <HeaderRows headers={flow.request_headers} trailers={flow.request_trailers} />;
      case "响应头": return <HeaderRows headers={flow.response_headers} trailers={flow.response_trailers} />;
      case "请求体": case "响应体": {
        const page = body();
        if (!page || !page.data) return <Text class={caption}>{busy() ? "正在读取正文" : error() || "没有可显示的正文"}</Text>;
        const full = page.encoding !== "base64" && page.offset === 0 && !page.has_more && !page.truncated;
        return <View class="gap-2">
          <View class={line + " flex-wrap"}>
            <Text class={caption}>{page.encoding === "base64" ? "Base64" : "正文"} {bytes(page.offset)}–{bytes(page.next_offset)}</Text>
            {page.offset > 0 && <Action label="回到开头" onPress={() => offset.set(0)} />}
            {page.has_more && <Action label="下一段" onPress={() => offset.set(page.next_offset)} />}
            {full && <Action label={raw() ? "格式化" : "原始文本"} onPress={() => raw.update(value => !value)} />}
          </View>
          {page.truncated && <Text class="text-xs text-tap-danger">只保存了部分正文</Text>}
          {page.decode_error && <Text class={caption}>只能显示已解码的部分</Text>}
          <Text class="font-mono text-xs bg-muted rounded-md p-3">{safeWrap(full && !raw() ? pretty(page.data) : page.data)}</Text>
        </View>;
      }
      case "AI 流式": {
        const frames = flow.sse_events ?? [];
        if (!flow.is_sse) return <Text class={caption}>这条响应没有 SSE 事件</Text>;
        const answer = frames.map(event => delta(event.data)).join("");
        return <View class="gap-3">
          <View class={line + " flex-wrap"}><Segments><Action label="合并回答" segment active={!timeline()} onPress={() => timeline.set(false)} /><Action label="逐帧时间轴" segment active={timeline()} onPress={() => timeline.set(true)} /></Segments><Text class={numeric + " text-muted-foreground"}>{frames.length}/{flow.sse_event_count} 帧</Text></View>
          {timeline() ? frames.map((item, index) => <View class="gap-1 border-b border-border pb-2"><Text class={numeric + " text-muted-foreground"}>#{index + 1}　+{item.offset_ms} ms　{item.event}{index > 0 ? "　间隔 " + (item.offset_ms - frames[index - 1].offset_ms) + " ms" : ""}</Text><Text class="font-mono text-xs">{safeWrap(pretty(item.data))}</Text></View>) : <Text class={answer ? "text-sm" : caption}>{answer || "未识别到回答文本，可查看逐帧时间轴"}</Text>}
        </View>;
      }
      default: return <View class="gap-3">
        <Text class="text-sm font-semibold">{flow.method} {flow.scheme}://{flow.host}{flow.path}</Text>
        <Text class={caption}>{flow.protocol}{flow.upstream_protocol ? " → " + flow.upstream_protocol : ""}</Text>
        <View class="flex-row gap-3 flex-wrap">
          {flow.capture_active && <Text class={caption}>采集中</Text>}
          {flow.is_sse && flow.stream_progress && <Text class={caption}>SSE 注释 {flow.stream_progress.sse_comment_count ?? 0} 条</Text>}
          {observations(flow).map(([label, value]) => <View class="rounded-lg bg-tap-well border border-border p-2 gap-1"><Text class={caption}>{label}</Text><Text class="font-mono text-sm">{value} ms</Text></View>)}
        </View>
        <Text class={caption}>请求 <Text class={numeric}>{bytes(flow.req_size)}</Text>　响应 <Text class={numeric}>{bytes(flow.res_size)}</Text>　<Text class={numeric}>{new Date(flow.created_at).toLocaleTimeString()}</Text></Text>
        {Boolean(flow.error) && <Text class="text-tap-danger">{flow.error}</Text>}
        {Boolean(flow.matched_rules?.length) && <View class="gap-1"><Text class="font-semibold">命中的规则</Text>{flow.matched_rules?.map(hit => <Text class={caption}>{hit.group}　{hit.action}{hit.line ? "（第 " + hit.line + " 行）" : ""}</Text>)}</View>}
      </View>;
    }
  }
  return <View class="flex-1">
    {props.flow && <View class={line + " justify-between px-3 py-2 border-b border-border"}><View class={line}><Text class="text-sm font-semibold">请求详情</Text><Text class={numeric + " rounded-md bg-muted px-1.5 py-1 " + (props.flow.status >= 400 ? "text-tap-danger" : "text-muted-foreground")}>{props.flow.status || "—"}</Text></View><Action label="编辑并重发" icon="redo" quiet iconOnly onPress={() => props.onReplay(props.flow!)} /></View>}
    <Scroll horizontal class="max-h-[47px] border-b border-border"><View class="px-2 py-1"><Segments>{tabs.map(item => <Action label={item} segment active={item === tab()} onPress={() => { offset.set(0); tab.set(item); }} />)}</Segments></View></Scroll>
    <Scroll class="flex-1"><View class="p-3" selectable>{props.flow ? content(props.flow) : <Text class={caption}>{props.selected ? "正在读取请求" : "选择一条请求查看详情"}</Text>}</View></Scroll>
  </View>;
}
