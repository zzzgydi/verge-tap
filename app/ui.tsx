import { Text, View, type JSX } from "nsh";
import { Button, Input, Tooltip } from "nsh/base";
import { Icon, type IconName, type IconTone } from "./icons";

export const caption = "text-xs text-muted-foreground";
export const numeric = "font-mono text-xs";
export const line = "flex-row items-center gap-2";
export const field = "min-h-8 border border-input bg-background rounded-md px-2.5 py-1.5 text-sm text-foreground placeholder:text-muted-foreground focus:border-primary transition-colors duration-150";
export const editor = "min-h-0 border border-input bg-tap-well rounded-lg font-mono focus-within:border-primary transition-colors duration-150";

const variants = {
  default: "bg-background border-border hover:bg-tap-hover active:bg-muted",
  quiet: "border-transparent hover:bg-tap-hover active:bg-muted",
  primary: "bg-primary border-transparent hover:bg-tap-primary-hover active:bg-tap-primary-pressed",
  active: "bg-accent border-transparent hover:bg-tap-accent-hover active:bg-tap-accent-hover",
  segment: "border-transparent hover:bg-tap-hover active:bg-tap-hover",
  selectedSegment: "bg-tap-raised border-border shadow-sm",
  danger: "bg-tap-danger-fill border-transparent hover:bg-tap-danger-hover active:bg-tap-danger-hover",
  warning: "bg-tap-warning-fill border-transparent hover:bg-tap-warning-hover active:bg-tap-warning-hover",
};

type ActionProps = {
  label: string;
  onPress: () => void;
  icon?: IconName;
  iconOnly?: boolean;
  primary?: boolean;
  active?: boolean;
  quiet?: boolean;
  danger?: boolean;
  warning?: boolean;
  nav?: boolean;
  segment?: boolean;
  disabled?: boolean;
  testID?: string;
};

export function Action(props: ActionProps) {
  const variant = () => props.danger ? "danger" : props.warning ? "warning" : props.primary ? "primary" :
    props.segment ? props.active ? "selectedSegment" : "segment" : props.active ? "active" : props.quiet ? "quiet" : "default";
  const tone = (): IconTone => props.danger ? "tap-danger" : props.warning ? "tap-warning" : props.primary ? "primary-foreground" :
    props.active ? "accent-foreground" : props.quiet || props.segment || props.nav ? "muted-foreground" : "foreground";
  return <Button testID={props.testID} accessibilityLabel={props.label} disabled={props.disabled} selected={props.active} onPress={props.onPress}
    tooltip={props.iconOnly ? <Tooltip class="bg-tap-raised border border-border rounded-md px-2 py-1 shadow-sm"><Text class={caption}>{props.label}</Text></Tooltip> : undefined}
    class={"flex-row items-center gap-2 border focus-visible:border-primary disabled:opacity-50 transition-colors duration-150 " +
      (props.nav ? "min-h-9 px-3 rounded-lg justify-start " : props.segment ? "h-7 px-2 rounded-md justify-center " : props.iconOnly ? "h-8 w-8 rounded-md justify-center " : "min-h-8 px-2.5 py-1 rounded-md justify-center ") + variants[variant()]}>
    {props.icon && <Icon name={props.icon} tone={tone()} />}
    {!props.iconOnly && <Text class={"min-w-0 text-sm truncate " + (props.active || props.primary ? "font-medium " : "") + "text-" + tone()}>{props.label}</Text>}
  </Button>;
}

export function Segments(props: { children?: JSX.Element }) {
  return <View class="self-start flex-row items-center gap-0.5 bg-muted rounded-lg p-0.5">{props.children}</View>;
}

export function PageHead(props: { title: string; children?: JSX.Element }) {
  return <View class={line + " min-h-14 shrink-0 justify-between border-b border-border px-5 py-2"}>
    <Text class="text-xl font-semibold text-foreground">{props.title}</Text>
    {props.children && <View class={line}>{props.children}</View>}
  </View>;
}

export function EmptyState(props: { icon: IconName; title: string; detail: string; action?: JSX.Element; testID?: string }) {
  return <View testID={props.testID} class="flex-1 min-h-0 justify-center items-center gap-4 p-5">
    <View class="items-center justify-center h-12 w-12 rounded-xl bg-accent"><Icon name={props.icon} tone="accent-foreground" size={24} /></View>
    <View class="items-center gap-1"><Text class="text-base text-center font-semibold text-foreground">{props.title}</Text><Text class={caption + " text-center"}>{props.detail}</Text></View>
    {props.action}
  </View>;
}

export function Field(props: { label: string; value: string; onChange: (value: string) => void; testID?: string; onSubmit?: () => void; mono?: boolean }) {
  return <View class="gap-1"><Text class={caption}>{props.label}</Text><Input testID={props.testID} accessibilityLabel={props.label} class={field + (props.mono ? " font-mono" : "")} value={props.value} onChange={e => props.onChange(e.value)} onSubmit={props.onSubmit} /></View>;
}
