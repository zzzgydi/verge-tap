import { Overlay, Text, View, context, effect, reduceMotion, signal, type Accessor, type JSX } from "nsh";
import { Dialog, Sheet, Toast, type ToastTransitionStatus } from "nsh/base";
import { Icon, type IconName } from "./icons";
import { Action, line } from "./ui";

const surface = "bg-tap-raised border border-border rounded-xl shadow-xl";
const backdrop = "bg-tap-scrim";

type Layer = { id: string; modal: boolean };

export function notifications(message: Accessor<Message | undefined>, dismiss: () => void) {
  const layers = signal<Layer[]>([]);
  return {
    message,
    dismiss,
    layer: () => layers().findLast(layer => layer.modal)?.id ?? layers().at(-1)?.id,
    add(layer: Layer) {
      layers.update(current => [...current, layer]);
      return () => layers.update(current => current.filter(open => open !== layer));
    },
  };
}

export const Notifications = context<ReturnType<typeof notifications> | undefined>(undefined);

function useNotificationLayer(id: string, open: Accessor<boolean>, modal: boolean) {
  const notifications = Notifications();
  effect(() => open() ? notifications?.add({ id, modal }) : undefined);
}


function OverlayHeader(props: { title: string; icon: IconName; close: () => void; danger?: boolean }) {
  return <View class={line + " justify-between"}>
    <View class={line}>
      <View class={"w-8 h-8 rounded-lg items-center justify-center " + (props.danger ? "bg-tap-danger-fill" : "bg-accent")}>
        <Icon name={props.icon} tone={props.danger ? "tap-danger" : "accent-foreground"} />
      </View>
      <Text class="text-base font-semibold text-foreground">{props.title}</Text>
    </View>
    <Action label="关闭" icon="x" iconOnly quiet onPress={props.close} />
  </View>;
}

export function Modal(props: { open: boolean; title: string; icon: IconName; close: () => void; danger?: boolean; wide?: boolean; children?: JSX.Element; footer?: JSX.Element; testID: string }) {
  useNotificationLayer(props.testID, () => props.open, true);
  return <Dialog testID={props.testID} backdropTestID={props.testID + "-backdrop"} open={props.open} accessibilityLabel={props.title}
    role={props.danger ? "alertdialog" : "dialog"} animation={reduceMotion() ? "none" : "fade"} class={surface + " m-auto gap-4 p-5 " + (props.wide ? "w-[464px]" : "w-[368px]")} backdropClass={backdrop}
    closeOnEscape closeOnBackdropPress onOpenChange={event => { if (!event.open) props.close(); }}>
    <OverlayHeader title={props.title} icon={props.icon} danger={props.danger} close={props.close} />
    {props.children}
    {props.footer && <View class={line + " justify-end"}>{props.footer}</View>}
    <Notification layer={props.testID} />
  </Dialog>;
}

export function Drawer(props: { open: boolean; title: string; icon: IconName; close: () => void; children?: JSX.Element }) {
  useNotificationLayer("request-drawer", () => props.open, false);
  return <Sheet side="right" open={props.open} accessibilityLabel={props.title} popupClass={surface + " w-[492px] m-2"}
    backdropClass={backdrop} closeOnEscape closeOnBackdropPress onOpenChange={event => { if (!event.open) props.close(); }}>
    <View class="flex-1 min-h-0">
      <View class="px-5 py-3 border-b border-border"><OverlayHeader title={props.title} icon={props.icon} close={props.close} /></View>
      {props.children}
      <Notification layer="request-drawer" />
    </View>
  </Sheet>;
}

export type Message = { text: string; error: boolean; phase: ToastTransitionStatus };

export function Notification(props: { layer?: string }) {
  const notifications = Notifications();
  if (!notifications) return null;
  const active = () => notifications.layer() === props.layer ? notifications.message() : undefined;
  return <>{active() && <Overlay class="fixed top-4 right-5 z-50">
    <Toast testID="notification" accessibilityLabel={active()?.text} role={active()?.error ? "alert" : "status"}
      transitionStatus={active()?.phase} swipeDirection={null}
      startingClass="opacity-0 -translate-y-1" endingClass="opacity-0 -translate-y-1"
      class={surface + " flex-row items-center gap-2.5 min-h-11 max-w-[420px] pl-3 pr-1.5 py-1.5 " + (reduceMotion() ? "" : "transition duration-150 ease-out")}>
      <Icon name={active()?.error ? "circle-alert" : "circle-check"} tone={active()?.error ? "tap-danger" : "tap-green"} size={18} />
      <Text class="shrink text-sm text-foreground">{active()?.text}</Text>
      <Action label="关闭提示" icon="x" iconOnly quiet onPress={notifications.dismiss} />
    </Toast>
  </Overlay>}</>;
}
