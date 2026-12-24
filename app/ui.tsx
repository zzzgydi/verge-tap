import { Text, View, signal, type JSX } from "nsh";
import { Button, Checkbox, Input, Switch, Tooltip } from "nsh/base";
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
  iconSize?: number;
  iconOnly?: boolean;
  compact?: boolean;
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
  const pulse = signal(0);
  const bump = () => {
    if (!props.disabled) pulse.update(count => count + 1);
  };
  const variant = () => props.danger ? "danger" : props.warning ? "warning" : props.primary ? "primary" :
    props.segment ? props.active ? "selectedSegment" : "segment" : props.active ? "active" : props.quiet ? "quiet" : "default";
  const tone = (): IconTone => props.danger ? "tap-danger" : props.warning ? "tap-warning" : props.primary ? "primary-foreground" :
    props.active ? "accent-foreground" : props.quiet || props.segment || props.nav ? "muted-foreground" : "foreground";
  const sizing = () => {
    if (props.nav) return "min-h-9 px-3 rounded-lg justify-start ";
    if (props.segment) return "h-7 px-2.5 rounded-md justify-center ";
    if (props.iconOnly) return props.compact ? "h-6 w-6 rounded-md justify-center " : "h-8 w-8 rounded-md justify-center ";
    if (props.compact) return "h-7 px-2 rounded-md justify-center ";
    return "min-h-8 px-2.5 py-1 rounded-md justify-center ";
  };
  return (
    <Button
      testID={props.testID}
      accessibilityLabel={props.label}
      disabled={props.disabled}
      selected={props.active}
      onMouseEnter={bump}
      onPress={() => { bump(); props.onPress(); }}
      tooltip={props.iconOnly ? <Tooltip class="bg-tap-raised border border-border rounded-md px-2 py-1 shadow-sm"><Text class={caption}>{props.label}</Text></Tooltip> : undefined}
      class={"shrink-0 flex-row items-center gap-2 border focus-visible:border-primary disabled:opacity-50 transition-colors duration-150 " + sizing() + variants[variant()]}
    >
      {props.icon && <Icon name={props.icon} tone={tone()} size={props.iconSize ?? (props.compact ? 14 : 16)} trigger={pulse()} />}
      {!props.iconOnly && (
        <Text class={"min-w-0 truncate " + (props.compact ? "text-xs " : "text-sm ") + (props.active || props.primary ? "font-medium " : "") + "text-" + tone()}>
          {props.label}
        </Text>
      )}
    </Button>
  );
}

export function TapSwitch(props: {
  checked: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
  accessibilityLabel: string;
  testID?: string;
  size?: "sm" | "md";
}) {
  const sm = () => props.size === "sm";
  return (
    <Switch
      testID={props.testID}
      accessibilityLabel={props.accessibilityLabel}
      checked={props.checked}
      disabled={props.disabled}
      hitSlop={{ top: 6, bottom: 6, left: 4, right: 4 }}
      onChange={event => props.onChange(event.checked)}
      class="shrink-0 flex-row items-center disabled:opacity-50"
      trackClass={
        (sm() ? "w-[30px] h-[18px] p-[2px] " : "w-[38px] h-[22px] p-[2px] ") +
        "shrink-0 flex-row items-center justify-start checked:justify-end rounded-full bg-input transition-colors duration-150 checked:bg-primary"
      }
      thumbClass={
        (sm() ? "size-[14px] " : "size-[18px] ") +
        "shrink-0 rounded-full bg-white shadow-sm"
      }
    />
  );
}

export function TapCheckbox(props: {
  checked: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
  accessibilityLabel: string;
  testID?: string;
}) {
  return (
    <Checkbox
      testID={props.testID}
      accessibilityLabel={props.accessibilityLabel}
      checked={props.checked}
      disabled={props.disabled}
      hitSlop={6}
      onChange={event => props.onChange(event.checked === true)}
      class="shrink-0 flex-row items-center disabled:opacity-50"
      indicatorClass="group size-4 shrink-0 items-center justify-center rounded-[5px] border border-input bg-background transition-colors duration-150 hover:border-primary checked:border-primary checked:bg-primary focus-visible:border-primary"
      indicator={
        <View class="hidden group-checked:flex items-center justify-center">
          <Icon name="check" tone="primary-foreground" size={11} />
        </View>
      }
    />
  );
}

export function Segments(props: { children?: JSX.Element }) {
  return <View class="self-start shrink-0 flex-row items-center gap-0.5 bg-muted rounded-lg p-0.5">{props.children}</View>;
}

export function PageHead(props: { title: string; children?: JSX.Element }) {
  return (
    <View desktop={{ windowDrag: true }} class={line + " min-h-12 shrink-0 justify-between border-b border-border px-5 py-2"}>
      <Text class="text-lg font-semibold text-foreground">{props.title}</Text>
      {props.children && <View class={line}>{props.children}</View>}
    </View>
  );
}

export function EmptyState(props: { icon: IconName; title: string; detail: string; action?: JSX.Element; testID?: string }) {
  return <View testID={props.testID} class="flex-1 min-h-0 justify-center items-center gap-4 p-5">
    <View class="items-center justify-center h-12 w-12 rounded-xl bg-accent"><Icon name={props.icon} tone="accent-foreground" size={24} /></View>
    <View class="items-center gap-1"><Text class="text-base text-center font-semibold text-foreground">{props.title}</Text><Text class={caption + " text-center"}>{props.detail}</Text></View>
    {props.action}
  </View>;
}

export function Field(props: { label: string; value: string; onChange: (value: string) => void; testID?: string; onSubmit?: () => void; mono?: boolean; placeholder?: string }) {
  return (
    <View class="gap-1">
      <Text class={caption}>{props.label}</Text>
      <Input
        testID={props.testID}
        accessibilityLabel={props.label}
        placeholder={props.placeholder}
        class={field + (props.mono ? " font-mono" : "")}
        value={props.value}
        onChange={event => props.onChange(event.value)}
        onSubmit={props.onSubmit}
      />
    </View>
  );
}
