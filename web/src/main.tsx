import { StrictMode, useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { QueryClientProvider } from "@tanstack/react-query";
import { FloatingDelayGroup } from "@floating-ui/react";
import { Menu, MenuButton, MenuItem, MenuItems } from "@headlessui/react";
import { Cpu, Database, EllipsisVertical, LogOut, Monitor, MonitorCog, Moon, PanelLeftClose, PanelLeftOpen, Sun } from "lucide-react";
import "./style.css";
import { logOut, query, start, useGuests, useMachine, usePlace, visible } from "./api";
import { GuestPage, guestLink, GuestsPage } from "./guests";
import { Away, Login, Logo, Mark } from "./login";
import { MachinePage } from "./machine";
import { readPref, writePref } from "./prefs";
import { NewGuestPage } from "./settings";
import { setTheme, storedTheme, type Theme } from "./theme";
import { follow, Transfers } from "./transfers";
import { Dialogs, stateText, Tooltip } from "./ui";
import { VolumesPage } from "./volumes";

type Section = "guests" | "volumes" | "machine";

function readRoute(): { section: Section; page: string; name: string; tab: string } {
  const [page, name = "", tab = ""] = location.hash.replace(/^#\/?/, "").split("/");
  if (page === "volumes" || page === "machine") return { section: page, page, name: "", tab: "" };
  if (page === "new") return { section: "guests", page, name: "", tab: "" };
  try {
    return { section: "guests", page: name && "guest", name: decodeURIComponent(name), tab };
  } catch {
    return { section: "guests", page: "", name: "", tab: "" }; // it is no name of a guest
  }
}

/** The page is in the address, so a reload and Back keep the place. */
function useRoute() {
  const [route, setRoute] = useState(readRoute);
  useEffect(() => {
    const update = () => setRoute(readRoute());
    addEventListener("hashchange", update);
    return () => removeEventListener("hashchange", update);
  }, []);
  return route;
}

function useMedia(text: string) {
  const [matches, setMatches] = useState(() => matchMedia(text).matches);
  useEffect(() => {
    const media = matchMedia(text);
    const update = () => setMatches(media.matches);
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, [text]);
  return matches;
}

const sections = [
  { section: "guests", label: "Guests", icon: Monitor },
  { section: "volumes", label: "Volumes", icon: Database },
  { section: "machine", label: "Machine", icon: Cpu },
] as const;

const themes: { value: Theme; label: string; icon: typeof Sun }[] = [
  { value: "system", label: "Like the system", icon: MonitorCog },
  { value: "light", label: "Light", icon: Sun },
  { value: "dark", label: "Dark", icon: Moon },
];

function MachineMenu() {
  const [theme, choose] = useState(storedTheme);
  return (
    <Menu>
      <MenuButton className="icon-button" aria-label="Appearance and log out">
        <EllipsisVertical size={16} />
      </MenuButton>
      <MenuItems anchor={{ to: "top end", gap: 6 }} className="menu-items">
        <p className="menu-heading">Appearance</p>
        {themes.map(({ value, label, icon: Icon }) => (
          <MenuItem key={value}>
            <button
              type="button"
              className="menu-item"
              aria-current={theme === value || undefined}
              onClick={() => {
                setTheme(value);
                choose(value);
              }}
            >
              <Icon size={15} />
              {label}
              {theme === value && <span className="dot" />}
            </button>
          </MenuItem>
        ))}
        <div className="menu-separator" />
        <MenuItem>
          <button type="button" className="menu-item" onClick={logOut}>
            <LogOut size={15} />
            Log out
          </button>
        </MenuItem>
      </MenuItems>
    </Menu>
  );
}

function Sidebar({ section, name }: { section: Section; name: string }) {
  const [collapsed, setCollapsed] = useState(() => readPref("sidebar") === "collapsed");
  const wide = useMedia("(min-width: 721px)"); // below that it is a bar on top
  const rail = collapsed && wide;
  const guests = visible(useGuests().data || []);
  const machine = useMachine().data;
  const toggle = () => {
    writePref("sidebar", collapsed ? null : "collapsed");
    setCollapsed(!collapsed);
  };
  return (
    <aside id="sidebar" className={`sidebar ${rail ? "collapsed" : ""}`}>
      <FloatingDelayGroup delay={{ open: 350, close: 80 }}>
        <div className="sidebar-head">
          {rail ? (
            <Tooltip label="Expand the side bar">
              <button type="button" className="rail-toggle" aria-label="Expand the side bar" aria-expanded={false} aria-controls="sidebar" onClick={toggle}>
                <Mark />
                <PanelLeftOpen size={18} aria-hidden />
              </button>
            </Tooltip>
          ) : (
            <>
              <a href="#/guests" className="logo-link">
                <Logo />
              </a>
              <button type="button" className="icon-button sidebar-toggle" aria-label="Collapse the side bar" title="Collapse the side bar" aria-expanded aria-controls="sidebar" onClick={toggle}>
                <PanelLeftClose size={16} />
              </button>
            </>
          )}
        </div>
        <nav aria-label="Pages">
          {sections.map(({ section: s, label, icon: Icon }) => (
            <div key={s} className="nav-section">
              <Tooltip disabled={!rail} label={label}>
                <a href={`#/${s}`} className="nav-link" aria-current={section === s ? (name ? "true" : "page") : undefined}>
                  <Icon size={17} />
                  <span className="nav-label">{label}</span>
                </a>
              </Tooltip>
              {s === "guests" && guests.length > 0 && (
                <div className="nav-guests">
                  {guests.map((g) => (
                    <a key={`${g.id} ${g.name}`} href={guestLink(g.name)} className="nav-link" title={stateText(g)} aria-current={name === g.name ? "page" : undefined}>
                      <span className={`dot ${g.state}`} />
                      <span className="nav-label">{g.name}</span>
                      <span className="sr-only">{stateText(g)}</span>
                    </a>
                  ))}
                </div>
              )}
            </div>
          ))}
        </nav>
        <div className="sidebar-foot">
          <div className="where">
            <strong>{location.hostname}</strong>
            <small>{machine?.name}</small>
          </div>
          <MachineMenu />
        </div>
      </FloatingDelayGroup>
    </aside>
  );
}

function Inside() {
  const { section, page, name, tab } = useRoute();
  const main = useRef<HTMLElement>(null);
  const first = useRef(true);
  useEffect(() => {
    const title = page === "new" ? "New guest" : name ? (tab === "console" ? `Console of ${name}` : name) : sections.find((s) => s.section === section)!.label;
    document.title = `${title} · Capybara OS`;
    // For the keyboard and for readers, the new page starts here.
    if (!first.current && page !== "new" && tab !== "console") main.current?.focus({ preventScroll: true });
    first.current = false;
  }, [section, page, name, tab]);
  useEffect(() => void follow(), []);
  return (
    <div className={`app-shell ${tab === "console" ? "with-console" : ""}`}>
      <button type="button" className="skip" onClick={() => main.current?.focus()}>
        Skip to the page
      </button>
      <Sidebar section={section} name={name} />
      <div className="main">
        {/* Another page starts at its top. */}
        <main className="content" ref={main} tabIndex={-1} key={`${section} ${page} ${name} ${tab}`}>
          {section === "volumes" ? (
            <VolumesPage />
          ) : section === "machine" ? (
            <MachinePage />
          ) : page === "new" ? (
            <NewGuestPage />
          ) : page === "guest" ? (
            <GuestPage name={name} tab={tab} />
          ) : (
            <GuestsPage />
          )}
        </main>
        <Transfers />
      </div>
    </div>
  );
}

function App() {
  const place = usePlace();
  if (place.at === "login") return <Login why={place.why} />;
  if (place.at === "away") return <Away reboot={place.reboot} />;
  if (place.at === "start") return null;
  return (
    <Dialogs>
      <Inside />
    </Dialogs>
  );
}

// Safari keeps the height of the page while the keyboard of a phone covers a
// part of it.
const seen = window.visualViewport;
if (seen && matchMedia("(pointer: coarse)").matches) {
  const update = () => {
    document.documentElement.style.setProperty("--height", `${seen.height}px`);
    window.scrollTo(0, 0);
  };
  seen.addEventListener("resize", update);
  update();
}

start();
createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={query}>
      <App />
    </QueryClientProvider>
  </StrictMode>,
);
