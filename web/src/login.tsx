// The way in, and what there is to say when the machine is away.
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { ArrowRight } from "lucide-react";
import { comeBack, logIn } from "./api";
import { Button, Input, Notice, Problem, useWork } from "./ui";

// The mark is the head of a capybara with a tangerine on it, as on the icon.
export const Mark = ({ size = 34 }: { size?: number }) => (
  <svg className="brand-mark" width={size} height={size} viewBox="0 0 32 32" aria-hidden="true">
    <path
      fillRule="evenodd"
      d="M2 16.400c-.2-3.400 1.800-5.100 5-5.900 4-1 7.600-2.700 11.600-3-.5-2.300.6-4.200 2.500-4.200 2.200 0 3.400 2.300 2.800 4.700 3.900 1.900 6.100 6 6.100 11.500V28.500H14c.5-2 .4-3.200-.4-4.500-3.300-.2-6.900-.5-9.200-1.900C2.300 20.800 2.100 18.600 2 16.400zM15.600 12.400a1.500 1.500 0 1 0 3 0 1.500 1.500 0 1 0-3 0zM4.500 14.300a.9.900 0 1 0 1.800 0 .9.900 0 1 0-1.800 0z"
    />
    <circle cx="12.500" cy="4.600" r="3.100" />
  </svg>
);

export const Logo = () => (
  <span className="logo">
    <Mark />
    <span>Capybara OS</span>
  </span>
);

const Front = ({ title, children }: { title: string; children: ReactNode }) => (
  <main className="login">
    <Logo />
    <div className="login-content">
      <h1>{title}</h1>
      {children}
    </div>
    {/* Two shapes behind the picture: one beside the form, one below it on a phone. */}
    <div className="login-art" aria-hidden="true">
      <svg className="login-art-wide" viewBox="0 0 700 1000" preserveAspectRatio="none">
        <path d="M330-10H710V1010H0C20 860 90 760 60 640 30 520 150 470 210 380 270 290 200 210 250 120 270 80 300 40 330-10z" />
      </svg>
      <svg className="login-art-narrow" viewBox="0 0 390 390" preserveAspectRatio="none">
        <path d="M0 400V150C50 150 70 90 130 80 190 70 210 20 270 10 320 2 350 0 400 0V400z" />
      </svg>
      <img src="/capybara.webp" alt="" width={800} height={1208} draggable={false} />
    </div>
  </main>
);

export function Login({ why }: { why: string }) {
  const { busy, error, run } = useWork();
  const password = useRef<HTMLInputElement>(null);
  useEffect(() => {
    document.title = "Log in · Capybara OS";
  }, []);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!(await run(() => logIn(password.current!.value)))) password.current?.select();
  };
  return (
    <Front title="Room for every guest.">
      <form method="post" onSubmit={submit}>
        {error ? <Problem error={error} /> : why && <Notice>{why}</Notice>}
        {/* For the browser's own store of passwords. */}
        <input type="text" name="username" autoComplete="username" value="root" hidden readOnly />
        <Input
          ref={password}
          label="Password"
          hint={
            <>
              You chose it when the machine first started. Forgotten? Type <code>password</code> on the machine to set a new one.
            </>
          }
          type="password"
          name="password"
          autoComplete="current-password"
          autoCapitalize="off"
          spellCheck={false}
          required
          autoFocus
        />
        <Button type="submit" kind="primary" busy={busy}>
          Log in <ArrowRight size={17} aria-hidden />
        </Button>
      </form>
    </Front>
  );
}

export function Away({ reboot }: { reboot: boolean }) {
  const [late, setLate] = useState(false);
  useEffect(() => {
    if (!reboot) return;
    let gone = false;
    let over = false;
    let timer = 0;
    const start = Date.now();
    const look = async () => {
      try {
        await fetch("/v1/session", { cache: "no-store", signal: AbortSignal.timeout(3000) });
        if (!over && (gone || Date.now() - start > 15_000)) return comeBack();
      } catch {
        gone = true;
      }
      if (over) return;
      setLate(Date.now() - start > 120_000);
      timer = window.setTimeout(look, 1500);
    };
    timer = window.setTimeout(look, 1500);
    return () => {
      over = true;
      clearTimeout(timer);
    };
  }, [reboot]);
  if (!reboot) {
    return (
      <Front title="Good night.">
        <p>The machine is powering off. You can close this page.</p>
      </Front>
    );
  }
  return (
    <Front title="Be right back.">
      <p>The machine is restarting.</p>
      <p role="status">
        {late
          ? "This is taking longer than usual. Have a look at the machine if you can. This page keeps trying."
          : "This usually takes less than a minute."}
      </p>
    </Front>
  );
}
