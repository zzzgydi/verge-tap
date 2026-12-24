import { writeFile } from "fs/promises";
import { Scroll, Text, View, effect, signal } from "nsh";
import { Dialog, Switch } from "nsh/base";
import { FileDialog } from "nsh/desktop";
import type { Certificate, Client, Settings } from "./api";
import { qrModules } from "./qr";
import { Action, Field, PageHead, caption, line } from "./ui";

const sections = ["常规与上游", "HTTPS 证书", "直通域名", "MCP", "外观"] as const;
const modes = [["auto", "自动识别本机代理"], ["explicit", "手动指定"], ["direct", "直连"]] as const;

function SettingRow(props: { title: string; detail?: string; children?: import("nsh").JSX.Element }) {
  return <View class={line + " justify-between border-b border-border py-3 gap-4"}>
    <View class="flex-1 gap-1"><Text class="font-semibold">{props.title}</Text>{props.detail && <Text class={caption}>{props.detail}</Text>}</View>
    {props.children}
  </View>;
}

export function SettingsPage(props: {
  api?: Client; data?: Settings; busy: boolean;
  save: (data: Partial<Settings>) => Promise<void>;
  rotate: () => Promise<void>;
  copy: (text: string) => void;
  failure: (error: unknown) => void;
}) {
  const section = signal<typeof sections[number]>("常规与上游");
  const mode = signal<Settings["upstream_mode"]>("auto");
  const address = signal("");
  const limit = signal("256");
  const host = signal("");
  const cert = signal<Certificate | undefined>(undefined);
  const dialog = signal<"phone" | "rotate" | undefined>(undefined);
  const certPath = () => cert()?.path ?? props.data?.runtime.ca_cert_path ?? "";
  const phoneURL = () => cert()?.lan_enabled ? "http://" + cert()?.lan_addr + "/ca-cert.pem" : "";

  effect(() => {
    const current = props.data;
    if (current) { mode.set(current.upstream_mode); address.set(current.upstream_url); limit.set(String(current.storage_mb)); }
  });
  effect(() => {
    const api = props.api;
    if (!api) return;
    const controller = new AbortController();
    void api.json<Certificate>("/api/settings/certificate", controller.signal).then(data => {
      if (!controller.signal.aborted) cert.set(data);
    }).catch(error => { if (!controller.signal.aborted) props.failure(error); });
    return () => controller.abort();
  });

  function save(data: Partial<Settings>, done?: () => void) {
    void props.save(data).then(done).catch(props.failure);
  }
  async function exportCert() {
    if (!props.api) return;
    try {
      const path = await FileDialog.saveFile({ title: "导出根证书", fileName: "verge-tap-ca.pem", buttonLabel: "导出" });
      if (!path) return;
      await writeFile(path, await (await props.api.request("/api/settings/certificate/pem")).text());
    } catch (error) { props.failure(error); }
  }
  function addHost() {
    const value = host().trim();
    if (value) save({ bypass_hosts: [...props.data?.bypass_hosts ?? [], value] }, () => host.set(""));
  }
  function copyMCP(tool: string) {
    const current = props.data;
    if (!current) return;
    const url = "http://" + current.runtime.api_addr + "/mcp";
    const auth = "Bearer " + current.mcp_token;
    if (tool === "Codex") props.copy('[mcp_servers.verge_tap]\nurl = "' + url + '"\nhttp_headers = { Authorization = "' + auth + '" }');
    else if (tool === "Claude Code") props.copy("claude mcp add --transport http verge-tap " + url + " --header 'Authorization: " + auth + "'");
    else props.copy(JSON.stringify({ mcpServers: { "verge-tap": { url, headers: { Authorization: auth } } } }, null, 2));
  }

  function body() {
    const current = props.data;
    if (!current) return <Text class={caption}>等待 verge-tapd</Text>;
    switch (section()) {
      case "常规与上游": return <>
        <SettingRow title="监听地址" detail={current.runtime.proxy_addr}><Action label="复制" onPress={() => props.copy(current.runtime.proxy_addr)} /></SettingRow>
        <SettingRow title="上游代理" detail={current.runtime.upstream || "当前直连"}><View class={line}>{modes.map(([id, title]) => <Action label={title} active={mode() === id} onPress={() => mode.set(id)} />)}</View></SettingRow>
        {mode() === "explicit" && <Field label="上游地址" value={address()} onChange={address.set} />}
        <Field label="存储上限（MB）" value={limit()} onChange={limit.set} />
        <View class={line}><Action label="保存设置" primary disabled={props.busy} onPress={() => save({ upstream_mode: mode(), upstream_url: address().trim(), storage_mb: Number(limit()) })} /></View>
      </>;
      case "HTTPS 证书": return <>
        <SettingRow title="根证书路径" detail={certPath()}><Action label="复制路径" onPress={() => props.copy(certPath())} /><Action label="导出证书" onPress={() => void exportCert()} /></SettingRow>
        <SettingRow title="macOS 钥匙串" detail="运行命令后，系统会要求输入管理员密码。"><Action label="复制信任命令" onPress={() => props.copy("sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain '" + certPath().replaceAll("'", "'\\''") + "'")} /></SettingRow>
        <SettingRow title="手机配置代理" detail="让手机和电脑连接同一个 Wi-Fi。"><Action label="手机扫码" onPress={() => dialog.set("phone")} /></SettingRow>
      </>;
      case "直通域名": return <>
        <Text class={caption}>这些域名的 HTTPS 连接会经代理转发，跳过解密与规则处理。可填 api.example.com 或 *.example.com。</Text>
        <Field label="域名" value={host()} onChange={host.set} onSubmit={addHost} />
        <View class={line}><Action label="添加域名" primary disabled={props.busy || !host().trim()} onPress={addHost} /></View>
        {current.bypass_hosts.map(item => <SettingRow title={item}><Action label="移除" danger disabled={props.busy} onPress={() => save({ bypass_hosts: current.bypass_hosts.filter(name => name !== item) })} /></SettingRow>)}
      </>;
      case "MCP": return <>
        <SettingRow title="只读 MCP 服务" detail={current.mcp_enabled ? "已启用" : "已停用"}>
          <Switch accessibilityLabel="启用 MCP" testID="mcp-enabled" checked={current.mcp_enabled} disabled={props.busy} onChange={e => save({ mcp_enabled: e.checked })} trackClass="w-9 h-5 rounded-full bg-muted checked:bg-primary" thumbClass="w-4 h-4 rounded-full bg-white checked:translate-x-4" />
        </SettingRow>
        <SettingRow title="独立只读令牌" detail="重置后，已配置的客户端需要更新令牌。"><Action label="复制令牌" onPress={() => props.copy(current.mcp_token)} /><Action label="重置令牌" danger disabled={props.busy} onPress={() => dialog.set("rotate")} /></SettingRow>
        <SettingRow title="接入配置" detail={"http://" + current.runtime.api_addr + "/mcp"}><View class={line}>{["Claude Code", "Codex", "Cursor"].map(tool => <Action label={tool} onPress={() => copyMCP(tool)} />)}</View></SettingRow>
        <SettingRow title="敏感信息" detail="只返回经过筛选的请求元数据。请求路径、查询参数、正文、认证字段和 Cookie 不对 MCP 开放。" />
      </>;
      case "外观": return <SettingRow title="主题"><View class={line}>{([["light", "浅色"], ["dark", "深色"]] as const).map(([id, label]) => <Action label={label} active={current.theme === id} disabled={props.busy} onPress={() => save({ theme: id })} />)}</View></SettingRow>;
    }
  }
  return <View class="flex-1">
    <PageHead title="设置" />
    <View class="flex-1 flex-row">
      <View class="w-[175px] p-3 gap-2 bg-tap-frame border-r border-border">{sections.map(item => <Action label={item} quiet active={section() === item} onPress={() => section.set(item)} />)}</View>
      <Scroll class="flex-1"><View class="p-4 gap-3"><Text class="text-base font-semibold">{section()}</Text>{body()}</View></Scroll>
    </View>
    <Dialog open={dialog() !== undefined} animation="fade" onOpenChange={e => { if (!e.open) dialog.set(undefined); }} class="bg-background rounded-lg" accessibilityLabel={dialog() === "phone" ? "手机配置代理与证书" : "重置令牌"}>
      <View class="w-[500px] p-5 gap-3">
        {dialog() === "phone" ? <>
          <Text class="text-lg font-semibold">手机配置代理与证书</Text>
          {phoneURL() ? <>
            <View class="self-start p-4 bg-white" accessibilityLabel="根证书地址二维码">{qrModules(phoneURL()).map(row => <View class="flex-row">{row.map(cell => <View class={"w-1 h-1 " + (cell ? "bg-black" : "bg-white")} />)}</View>)}</View>
            <Text>{cert()?.lan_addr}</Text><Action label="复制证书地址" onPress={() => props.copy(phoneURL())} />
            <Text>在手机的 Wi-Fi 设置中填写上面的代理地址。扫描二维码安装根证书，并在系统设置里信任它。</Text>
          </> : <>
            <Text>当前仅监听本机。重启守护进程时用 --lan-host 指定这台电脑的局域网 IPv4 地址。</Text>
            <Text class="font-mono text-sm">{cert()?.lan_addrs?.join("\n") || "未检测到可用的局域网 IPv4 地址"}</Text>
          </>}
        </> : <><Text class="text-lg font-semibold">重置只读令牌</Text><Text>旧令牌会立即失效。</Text></>}
        <View class={line + " justify-end"}>
          <Action label={dialog() === "phone" ? "关闭" : "取消"} onPress={() => dialog.set(undefined)} />
          {dialog() === "rotate" && <Action label="重置" primary disabled={props.busy} onPress={() => void props.rotate().then(() => dialog.set(undefined)).catch(props.failure)} />}
        </View>
      </View>
    </Dialog>
  </View>;
}
