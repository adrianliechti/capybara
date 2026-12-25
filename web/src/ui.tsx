import {
  cloneElement,
  createContext,
  useCallback,
  useContext,
  useId,
  useState,
  type ButtonHTMLAttributes,
  type FormEvent,
  type HTMLProps,
  type InputHTMLAttributes,
  type ReactElement,
  type ReactNode,
  type Ref,
} from "react";
import {
  FloatingPortal,
  autoUpdate,
  flip,
  offset,
  shift,
  useDelayGroup,
  useDismiss,
  useFloating,
  useFocus,
  useHover,
  useInteractions,
  useMergeRefs,
  useRole,
  useTransitionStyles,
  type Placement,
} from "@floating-ui/react";
import {
  Dialog,
  DialogBackdrop,
  DialogPanel,
  DialogTitle,
  Listbox,
  ListboxButton,
  ListboxOption,
  ListboxOptions,
  Radio,
  RadioGroup,
} from "@headlessui/react";
import { Check, CheckCircle2, ChevronDown, CircleAlert, Loader2, TriangleAlert, X, type LucideIcon } from "lucide-react";
import { message } from "./api";
import type { Guest } from "./types";

/* Buttons */

type ButtonProps = ButtonHTMLAttributes<HTMLButtonElement> & {
  kind?: "" | "primary" | "danger" | "danger-solid" | "subtle";
  small?: boolean;
  icon?: LucideIcon;
  busy?: boolean;
};

export function Button({ kind = "", small, icon: Icon, busy, children, className = "", type = "button", ...rest }: ButtonProps) {
  return (
    <button
      type={type}
      className={`button ${kind} ${small ? "small" : ""} ${className}`}
      aria-busy={busy || undefined}
      disabled={busy || rest.disabled}
      {...rest}
    >
      {busy ? <Loader2 size={15} className="spin" /> : Icon && <Icon size={small ? 14 : 16} />}
      {children}
    </button>
  );
}

/* Messages */

export function Notice({ tone = "", children }: { tone?: "" | "warning" | "danger" | "positive"; children: ReactNode }) {
  const Icon = tone === "positive" ? CheckCircle2 : tone === "warning" ? TriangleAlert : CircleAlert;
  return (
    <div role={tone === "danger" ? "alert" : "status"} className={`notice ${tone}`}>
      <Icon size={16} />
      <div>{children}</div>
    </div>
  );
}

export const Problem = ({ error }: { error: unknown }) => (error ? <Notice tone="danger">{message(error)}</Notice> : null);

export const Loading = () => (
  <div className="table-loading" role="status">
    <Loader2 size={16} className="spin" />
    One moment…
  </div>
);

export function Empty({ icon: Icon, title, children, action }: { icon: LucideIcon; title: string; children: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <div className="empty-icon">
        <Icon size={22} />
      </div>
      <h2>{title}</h2>
      <p>{children}</p>
      {action}
    </div>
  );
}

export function Pill({ children, tone = "" }: { children: ReactNode; tone?: string }) {
  return (
    <span className={`pill ${tone}`}>
      <span className="dot" />
      {children}
    </span>
  );
}

const states = { running: "positive", waiting: "warning", off: "" };

export const stateText = (g: Guest) =>
  g.state === "running" ? "Running" : g.state === "off" ? "Off" : g.starts_in_s ? `Starts again in ${g.starts_in_s} s` : "Starts again";

export const State = ({ guest }: { guest: Guest }) => <Pill tone={states[guest.state]}>{stateText(guest)}</Pill>;

/* Parts of pages */

export function Page({
  title,
  description,
  above,
  aside,
  tabs,
  full = false,
  children,
}: {
  title: string;
  description?: string;
  above?: { label: string; href: string };
  aside?: ReactNode;
  tabs?: { label: string; href: string; icon: LucideIcon; current: boolean }[];
  /** The page has the height of the window, and a part of it scrolls. */
  full?: boolean;
  children: ReactNode;
}) {
  return (
    <div className={`page ${full ? "full" : ""}`}>
      <div className={`page-heading ${tabs ? "with-tabs" : ""}`}>
        <div>
          {above && (
            <p className="crumb">
              <a href={above.href}>{above.label}</a> /
            </p>
          )}
          <h1>{title}</h1>
          {description && <p>{description}</p>}
        </div>
        {aside && <div className="page-aside">{aside}</div>}
      </div>
      {tabs && (
        <nav className="tabs" aria-label={title}>
          {tabs.map(({ label, href, icon: Icon, current }) => (
            <a key={href} href={href} aria-current={current ? "page" : undefined}>
              <Icon size={15} />
              {label}
            </a>
          ))}
        </nav>
      )}
      {children}
    </div>
  );
}

export function Panel({ title, aside, children, flush = false }: { title?: string; aside?: ReactNode; children: ReactNode; flush?: boolean }) {
  return (
    <section className={`panel ${flush ? "flush" : ""}`}>
      {title && (
        <div className="panel-head">
          <h2>{title}</h2>
          {aside}
        </div>
      )}
      {children}
    </section>
  );
}

export function Stat({
  icon: Icon,
  title,
  value,
  of,
  children,
  attention,
  href,
}: {
  icon: LucideIcon;
  title: string;
  value: string;
  of?: string;
  children: ReactNode;
  attention?: boolean;
  href?: string;
}) {
  const Tag = href ? "a" : "div";
  return (
    <Tag className={`stat ${attention ? "attention" : ""}`} href={href}>
      <span className="stat-head">
        {title}
        <Icon size={16} />
      </span>
      <strong>
        {value}
        {of && <span className="stat-suffix">/ {of}</span>}
      </strong>
      <small>{children}</small>
    </Tag>
  );
}

export type Fact = [name: string, value: ReactNode, hint?: ReactNode] | false | "" | undefined;

export const Facts = ({ rows }: { rows: Fact[] }) => (
  <dl className="facts">
    {rows.map(
      (row) =>
        row && (
          <div key={row[0]}>
            <dt>{row[0]}</dt>
            <dd>
              {row[1]}
              {row[2] && <small>{row[2]}</small>}
            </dd>
          </div>
        ),
    )}
  </dl>
);

export function Meter({ value, max, label }: { value: number; max: number; label: string }) {
  const share = max ? Math.min(1, value / max) : 0;
  return (
    <div className={`meter ${share > 0.9 ? "attention" : ""}`} role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(share * 100)}>
      <span style={{ width: `${share * 100}%` }} />
    </div>
  );
}

/** The first cell of a row, with its sign. */
export const Lead = ({ icon: Icon, children }: { icon: LucideIcon; children: ReactNode }) => (
  <div className="lead">
    <span className="kind-icon">
      <Icon size={16} />
    </span>
    <div>{children}</div>
  </div>
);

/* Forms */

export function Field({ label, hint, id, children }: { label: string; hint?: ReactNode; id?: string; children: ReactNode }) {
  return (
    <div className="field">
      <label className="field-label" htmlFor={id}>
        {label}
      </label>
      {children}
      {hint && <p className="field-hint" id={id && `${id}-hint`}>{hint}</p>}
    </div>
  );
}

type InputProps = InputHTMLAttributes<HTMLInputElement> & {
  label: string;
  hint?: ReactNode;
  ref?: Ref<HTMLInputElement>;
};

export function Input({ label, hint, ...rest }: InputProps) {
  const id = useId();
  return (
    <Field label={label} hint={hint} id={id}>
      <input id={id} className="input" aria-describedby={hint ? `${id}-hint` : undefined} {...rest} />
    </Field>
  );
}

/** Attributes of an input for something that is no word of a language. */
export const exact = { autoCapitalize: "off", autoComplete: "off", autoCorrect: "off", spellCheck: false } as const;

export function Checkbox({ label, hint, ...rest }: InputProps) {
  return (
    <label className="check">
      <input type="checkbox" {...rest} />
      <span>
        {label}
        {hint && <small>{hint}</small>}
      </span>
    </label>
  );
}

export function Select({
  label,
  value,
  onChange,
  options,
  hint,
  bare = false,
}: {
  label: string;
  value: string;
  onChange: (value: string) => void;
  options: readonly { value: string; label: string; disabled?: boolean }[];
  hint?: ReactNode;
  /** Only the control, whose label nobody sees. */
  bare?: boolean;
}) {
  const id = useId();
  const box = (
    <Listbox value={value} onChange={onChange}>
      <ListboxButton id={id} aria-label={bare ? label : undefined} className="select-button">
        <span>{options.find((o) => o.value === value)?.label || value || "Choose…"}</span>
        <ChevronDown size={14} className="shrink-0 text-muted" />
      </ListboxButton>
      <ListboxOptions anchor="bottom start" className="select-options">
        {options.map((o) => (
          <ListboxOption key={o.value} value={o.value} disabled={o.disabled} className="select-option">
            {({ selected }) => (
              <>
                <span>{o.label}</span>
                {selected && <Check size={14} className="shrink-0" />}
              </>
            )}
          </ListboxOption>
        ))}
      </ListboxOptions>
    </Listbox>
  );
  return bare ? (
    box
  ) : (
    <Field label={label} hint={hint} id={id}>
      {box}
    </Field>
  );
}

/** Large options with a title and a description. */
export function Choice<T extends string>({
  label,
  value,
  onChange,
  options,
}: {
  label: string;
  value: T;
  onChange: (value: T) => void;
  options: readonly { value: T; label: string; description: string; icon: LucideIcon }[];
}) {
  return (
    <RadioGroup value={value} onChange={onChange} aria-label={label} className="choice-cards">
      {options.map(({ value, label, description, icon: Icon }) => (
        <Radio key={value} value={value} className="choice-card">
          <span className="choice-icon">
            <Icon size={17} />
          </span>
          <span className="choice-text">
            <strong>{label}</strong>
            <small>{description}</small>
          </span>
          <span className="choice-check" aria-hidden>
            <Check size={12} strokeWidth={3} />
          </span>
        </Radio>
      ))}
    </RadioGroup>
  );
}

export function Segmented<T extends string>({
  label,
  value,
  onChange,
  options,
}: {
  label: string;
  value: T;
  onChange: (value: T) => void;
  options: readonly { value: T; label: ReactNode }[];
}) {
  return (
    <RadioGroup value={value} onChange={onChange} aria-label={label} className="segmented">
      {options.map((o) => (
        <Radio key={o.value} value={o.value} className="segment">
          {o.label}
        </Radio>
      ))}
    </RadioGroup>
  );
}

/** Runs what a form does, and says so meanwhile and if it fails. */
export function useWork() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const run = useCallback(async (work: () => unknown) => {
    setBusy(true);
    setError(null);
    try {
      await work();
      return true;
    } catch (e) {
      setError(e);
      return false;
    } finally {
      setBusy(false);
    }
  }, []);
  return { busy, error, run };
}

/* Dialogs */

type Question = {
  title: string;
  content: ReactNode;
  /** What the button says, and does. If that fails, the dialog shows why and stays. */
  action?: string;
  run?: (data: FormData) => unknown;
  danger?: boolean;
};

const Asking = createContext<(question: Question) => void>(() => {});

export const useAsk = () => useContext(Asking);

/** Says something that needs no answer. */
export function useTell() {
  const ask = useAsk();
  return useCallback((title: string, ...content: ReactNode[]) => ask({ title, content: content.map((c, i) => <p key={i}>{c}</p>) }), [ask]);
}

export function Dialogs({ children }: { children: ReactNode }) {
  const [question, setQuestion] = useState<Question | null>(null);
  return (
    <Asking.Provider value={setQuestion}>
      {children}
      {question && <Answer key={question.title} question={question} close={() => setQuestion((q) => (q === question ? null : q))} />}
    </Asking.Provider>
  );
}

function Answer({ question: { title, content, action, run, danger }, close }: { question: Question; close: () => void }) {
  const { busy, error, run: work } = useWork();
  const submit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    e.stopPropagation(); // a form of the page can be around it
    const data = new FormData(e.currentTarget);
    if (await work(() => run?.(data))) close();
  };
  return (
    <Dialog open onClose={close} className="modal-layer">
      <DialogBackdrop transition className="modal-backdrop" />
      <div className="modal-positioner">
        <DialogPanel transition className="modal-panel">
          <form onSubmit={submit}>
            <div className="modal-head">
              <DialogTitle as="h2">{title}</DialogTitle>
              <button type="button" className="icon-button" aria-label="Close dialog" onClick={close}>
                <X size={18} />
              </button>
            </div>
            <div className="modal-copy">{content}</div>
            <Problem error={error} />
            <div className="modal-actions">
              {/* What destroys something is not one Return away. */}
              {run && (
                <Button onClick={close} autoFocus={danger}>
                  Cancel
                </Button>
              )}
              <Button type="submit" kind={danger ? "danger-solid" : "primary"} busy={busy} autoFocus={!run}>
                {action || "Close"}
              </Button>
            </div>
          </form>
        </DialogPanel>
      </div>
    </Dialog>
  );
}

/**
 * A small label beside its child on hover or keyboard focus. Siblings inside a
 * FloatingDelayGroup open at once after the first one's delay.
 */
export function Tooltip({
  label,
  placement = "right",
  disabled = false,
  children,
}: {
  label: ReactNode;
  placement?: Placement;
  disabled?: boolean;
  children: ReactElement<HTMLProps<Element>>;
}) {
  const [open, setOpen] = useState(false);
  const { refs, floatingStyles, context } = useFloating({
    open: open && !disabled,
    onOpenChange: setOpen,
    placement,
    middleware: [offset(8), flip(), shift({ padding: 8 })],
    whileElementsMounted: autoUpdate,
  });
  const { delay } = useDelayGroup(context);
  const { getReferenceProps, getFloatingProps } = useInteractions([
    useHover(context, { delay, move: false, enabled: !disabled, mouseOnly: true }),
    useFocus(context, { enabled: !disabled }),
    useDismiss(context, { referencePress: true }),
    useRole(context, { role: "tooltip" }),
  ]);
  const { isMounted, styles } = useTransitionStyles(context, { duration: { open: 120, close: 80 }, initial: { opacity: 0 } });
  const ref = useMergeRefs([refs.setReference, children.props.ref]);
  return (
    <>
      {cloneElement(children, getReferenceProps({ ref, ...children.props }))}
      {isMounted && (
        <FloatingPortal>
          <div ref={refs.setFloating} className="tooltip" style={{ ...floatingStyles, ...styles }} {...getFloatingProps()}>
            {label}
          </div>
        </FloatingPortal>
      )}
    </>
  );
}
