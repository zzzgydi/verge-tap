import { writeFile } from "fs/promises";
import { Scroll, Text, View, effect, signal } from "nsh";
import { FileDialog } from "nsh/desktop";
import type { Certificate, Client, Settings } from "./api";
import { qrModules } from "./qr";
import { Action, EmptyState, Field, PageHead, Segments, TapSwitch, caption, field, line, numeric } from "./ui";
import { Icon, type IconName } from "./icons";
import { Modal } from "./overlays";
import { Input } from "nsh/base";

const sections = {
  "常规与上游": "sliders",
  "HTTPS 证书": "shield-check",
  "直通域名": "globe",
  MCP: "bot",
  "外观": "palette",
} as const satisfies Record<string, IconName>;
type Section = keyof typeof sections;
const sectionNames = Object.keys(sections) as Section[];
const modes = [["auto", "自动识别本机代理"], ["explicit", "手动指定"], ["direct", "直连"]] as const;

function SettingRow(props: { title: string; detail?: string; mono?: boolean; children?: import("nsh").JSX.Element }) {
  return (
    <View class="min-h-14 flex-row items-center justify-between gap-6 border-b border-border py-3.5 pr-1">
      <View class="flex-1 min-w-0 gap-1">
        <Text class="text-sm font-medium text-foreground">{props.title}</Text>
        {props.detail && <Text class={props.mono ? numeric + " text-muted-foreground" : caption}>{props.detail}</Text>}
      </View>
      {props.children && <View class={line + " shrink-0"}>{props.children}</View>}
    </View>
  );
}

export function SettingsPage(props: {
  api?: Client; data?: Settings; busy: boolean;
  save: (data: Partial<Settings>) => Promise<void>;
  rotate: () => Promise<void>;
  copy: (text: string) => void;
  failure: (error: unknown) => void;
}) {
  const section = signal<Section>("常规与上游");
  const sectionPulse = signal(0);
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

  function selectSection(next: Section) {
    section.set(next);
    sectionPulse.update(count => count + 1);
  }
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
    if (!current) return <EmptyState icon="network" title="代理未连接" detail="启动 verge-tapd 后，即可修改设置" />;
    switch (section()) {
      case "常规与上游": return <>
        <SettingRow title="监听地址" detail={current.runtime.proxy_addr} mono><Action label="复制" icon="copy" onPress={() => props.copy(current.runtime.proxy_addr)} /></SettingRow>
        <SettingRow title="上游代理" detail={current.runtime.upstream || "当前直连"} mono={Boolean(current.runtime.upstream)}><Segments>{modes.map(([id, title]) => <Action label={title} segment active={mode() === id} onPress={() => mode.set(id)} />)}</Segments></SettingRow>
        {mode() === "explicit" && <View class="pt-1"><Field label="上游地址" mono placeholder="http://127.0.0.1:7897" value={address()} onChange={address.set} /></View>}
        <View class="max-w-[184px] pt-1"><Field label="存储上限（MB）" mono value={limit()} onChange={limit.set} /></View>
        <View class={line + " pt-2"}><Action label="保存设置" icon="check" primary disabled={props.busy} onPress={() => save({ upstream_mode: mode(), upstream_url: address().trim(), storage_mb: Number(limit()) })} /></View>
      </>;
      case "HTTPS 证书": return <>
        <SettingRow title="根证书路径" detail={certPath()} mono><Action label="复制路径" icon="copy" disabled={!certPath()} onPress={() => props.copy(certPath())} /><Action label="导出证书" icon="arrow-down" onPress={() => void exportCert()} /></SettingRow>
        <SettingRow title="macOS 钥匙串" detail="运行命令后，系统会要求输入管理员密码。"><Action label="复制信任命令" icon="square-terminal" disabled={!certPath()} onPress={() => props.copy("sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain '" + certPath().replaceAll("'", "'\\''") + "'")} /></SettingRow>
        <SettingRow title="手机配置代理" detail="让手机和电脑连接同一个 Wi-Fi。"><Action label="手机扫码" icon="frame" onPress={() => dialog.set("phone")} /></SettingRow>
      </>;
      case "直通域名": return <>
        <Text class={caption}>这些域名的 HTTPS 连接会经代理转发，跳过解密与规则处理。可填 api.example.com 或 *.example.com。</Text>
        <View class={line + " pt-1"}>
          <Input accessibilityLabel="域名" placeholder="例如 *.apple.com 或 api.example.com" class={field + " flex-1 font-mono"} value={host()} onChange={event => host.set(event.value)} onSubmit={addHost} />
          <Action label="添加域名" icon="plus" primary disabled={props.busy || !host().trim()} onPress={addHost} />
        </View>
        {current.bypass_hosts.map(item => <SettingRow title={item} mono><Action label="移除" icon="trash" danger disabled={props.busy} onPress={() => save({ bypass_hosts: current.bypass_hosts.filter(name => name !== item) })} /></SettingRow>)}
      </>;
      case "MCP": return <>
        <SettingRow title="只读 MCP 服务" detail={current.mcp_enabled ? "已启用" : "已停用"}>
          <TapSwitch accessibilityLabel="启用 MCP" testID="mcp-enabled" checked={current.mcp_enabled} disabled={props.busy} onChange={checked => save({ mcp_enabled: checked })} />
        </SettingRow>
        <SettingRow title="独立只读令牌" detail="重置后，已配置的客户端需要更新令牌。"><Action label="复制令牌" icon="copy" onPress={() => props.copy(current.mcp_token)} /><Action label="重置令牌" icon="rotate-cw" danger disabled={props.busy} onPress={() => dialog.set("rotate")} /></SettingRow>
        <SettingRow title="接入配置" detail={"http://" + current.runtime.api_addr + "/mcp"} mono>{["Claude Code", "Codex", "Cursor"].map(tool => <Action label={tool} icon="copy" onPress={() => copyMCP(tool)} />)}</SettingRow>
        <SettingRow title="敏感信息" detail="默认只返回元数据。若内核启动时开启 --mcp-allow-content，已授权客户端可按流读取脱敏后的业务内容。" />
      </>;
      case "外观": return <SettingRow title="主题"><Segments>{([["light", "浅色"], ["dark", "深色"]] as const).map(([id, label]) => <Action label={label} segment active={current.theme === id} disabled={props.busy} onPress={() => save({ theme: id })} />)}</Segments></SettingRow>;
    }
  }
  const close = () => dialog.set(undefined);
  const phone = () => dialog() === "phone";
  return <>
    <View class="flex-1 min-h-0">
      <PageHead title="设置" />
      <View class="flex-1 min-h-0 flex-row">
        <View class="w-[172px] shrink-0 p-2 gap-1 bg-tap-well border-r border-border">
          {sectionNames.map(item => <Action label={item} icon={sections[item]} nav quiet active={section() === item} onPress={() => selectSection(item)} />)}
        </View>
        <Scroll class="flex-1 min-w-0">
          <View class="px-6 py-5 gap-3">
            <View class={line + " pb-3 border-b border-border"}>
              <Icon name={sections[section()]} tone="accent-foreground" size={18} trigger={sectionPulse()} />
              <Text class="text-base font-semibold text-foreground">{section()}</Text>
            </View>
            {body()}
          </View>
        </Scroll>
      </View>
    </View>
    <Modal testID="settings-modal" open={dialog() !== undefined} title={phone() ? "手机配置代理与证书" : "重置只读令牌"}
      icon={phone() ? "frame" : "rotate-cw"} danger={!phone()} wide={phone()} close={close}
      footer={phone() ? <Action label="完成" icon="check" primary onPress={close} /> : <>
        <Action label="取消" onPress={close} />
        <Action label="重置" icon="rotate-cw" danger disabled={props.busy} onPress={() => void props.rotate().then(close).catch(props.failure)} />
      </>}>
      {phone() ? phoneURL() ? <View class="gap-4">
        <View class="rounded-lg border border-border bg-tap-well py-4 items-center" accessible accessibilityLabel="根证书地址二维码">
          <View class="p-4 bg-white">{qrModules(phoneURL()).map(row => <View class="flex-row">{row.map(cell => <View class={"w-1 h-1 " + (cell ? "bg-black" : "bg-white")} />)}</View>)}</View>
        </View>
        <View class={line + " justify-between"}><Text class="font-mono text-sm">{cert()?.lan_addr}</Text><Action label="复制证书地址" icon="copy" onPress={() => props.copy(phoneURL())} /></View>
        <Text class="text-sm text-muted-foreground">在手机的 Wi-Fi 设置里填写代理地址。然后扫码安装根证书，并在系统设置里信任它。</Text>
      </View> : <View class="gap-2">
        <Text class="text-sm text-muted-foreground">当前只接受本机连接。重启 verge-tapd 时，用 --lan-host 指定这台电脑的局域网 IPv4 地址。</Text>
        <Text class="font-mono text-sm">{cert()?.lan_addrs?.join("\n") || "未检测到可用的局域网 IPv4 地址"}</Text>
      </View> : <Text class="text-sm text-muted-foreground">旧令牌会立即失效，已接入的客户端需要更新配置。</Text>}
    </Modal>
  </>;
}
