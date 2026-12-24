// The frame of the pages, and the way in.
import { button, busy, error, field, h, logIn, logOut, resume, watch, whenLost } from "./lib.js";
import { guestPage, guestsPage, newGuestPage } from "./guests.js";
import { consolePage } from "./console.js";
import { follow, transferList, volumesPage } from "./volumes.js";
import { machinePage } from "./machine.js";

// The address of capy has the token behind the # sign. If somebody opens it
// here, at least it does not stay in the address bar.
const exposed = location.hash && !location.hash.startsWith("#/");
if (exposed) history.replaceState(null, "", location.pathname);

const pages = [
  [/^#\/guests\/([^/]+)\/console$/, consolePage, "Guests", (name) => `Console of ${name}`],
  [/^#\/guests\/([^/]+)$/, guestPage, "Guests", (name) => name],
  [/^#\/new$/, newGuestPage, "Guests", () => "New guest"],
  [/^#\/volumes$/, volumesPage, "Volumes", () => "Volumes"],
  [/^#\/machine$/, machinePage, "Machine", () => "Machine"],
  [/^/, guestsPage, "Guests", () => "Guests"],
];

let end = null;

function leavePage() {
  end?.();
  end = null;
}

const link = (text, href) => h("a", { href }, text);
const nav = h("nav", { "aria-label": "Pages" }, link("Guests", "#/guests"), link("Volumes", "#/volumes"), link("Machine", "#/machine"));

function open() {
  leavePage();
  document.querySelectorAll("dialog").forEach((d) => d.close());
  const [, page, tab, title] = pages.find(([path]) => path.test(location.hash));
  const match = location.hash.match(pages.find(([path]) => path.test(location.hash))[0]);
  let name = match[1] || "";
  try { name = decodeURIComponent(name); } catch { /* it is no name of a guest then */ }
  document.title = `${title(name)} · Capybara`;
  for (const a of nav.children) a.textContent === tab ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current");
  const main = h("main", { id: "main", tabindex: "-1" });
  const old = document.querySelector("main");
  old.replaceWith(main);
  end = page(main, name, gone);
  if (page !== consolePage && page !== newGuestPage) main.focus({ preventScroll: true });
  scrollTo(0, 0);
}

function frame() {
  document.body.className = "";
  document.body.replaceChildren(
    button("Skip to the page", () => document.querySelector("main").focus(), "skip"),
    h("header", { class: "top" }, h("div", { class: "brand" }, "Capybara", h("span", {}, location.hostname)), nav, button("Log out", logOut, "plain")),
    h("main"), transferList());
  window.onhashchange = open;
  open();
  follow();
}

function only(...content) {
  leavePage();
  window.onhashchange = null;
  document.body.className = "";
  document.querySelectorAll("dialog").forEach((d) => d.close());
  document.body.replaceChildren(h("main", { id: "main" }, content));
}

let rebooting = false;

function login(why = "") {
  if (rebooting) why = "The machine is back. Log in again.";
  rebooting = false;
  document.title = "Log in · Capybara";
  const token = h("input", { type: "password", name: "password", required: true, autocomplete: "current-password", autocapitalize: "off", spellcheck: "false" });
  const problem = h("div", {}, why && h("p", { class: "notice", role: "status" }, why));
  const go = h("button", { type: "submit", class: "primary" }, "Log in");
  only(h("form", {
    class: "card login", method: "post",
    onsubmit: (e) => {
      e.preventDefault();
      busy(go, async () => {
        // Also take the whole address that api prints.
        const text = token.value.trim();
        try {
          await logIn(text.match(/(?:^|#)([0-9a-f]{32})(?:\.|$)/i)?.[1] || text);
          frame();
        } catch (e) {
          problem.replaceChildren(error(e.status === 401 ? "This is not the token of this machine." : e.message));
          token.select();
        }
      });
    },
  }, h("div", {}, h("h1", {}, "Capybara"), h("p", { class: "quiet" }, location.host)),
  problem,
  // For the browser's own store of passwords.
  h("input", { type: "text", name: "username", autocomplete: "username", value: "capybara", hidden: true, readonly: true }),
  field("Token", token, "Type api in Capybara's shell. The token is the 32 characters after the # sign."), go,
  h("details", {}, h("summary", {}, "Is this the right machine?"),
    h("p", {}, "Your browser warned you, because the machine made its certificate itself. Compare the certificate's SHA-256 fingerprint, which the browser shows, with the one that ", h("code", {}, "api"), " shows on the machine, or ", h("code", {}, "capy web"), " on another computer."),
    h("p", {}, "If they differ, do not enter the token. Something between you and the machine could read it."))));
  token.focus();
}

// gone waits for the machine to come back after a reboot.
function gone(reboot) {
  if (!reboot) return only(h("div", { class: "card login" }, h("h1", {}, "The machine powers off"), h("p", {}, "You can close this page.")));
  const text = h("p", { role: "status" }, "This usually takes less than a minute.");
  only(h("div", { class: "card login" }, h("h1", {}, "The machine starts again"), text));
  rebooting = true;
  const start = Date.now();
  let away = false;
  const stop = watch(async () => {
    try {
      await fetch("/v1/session", { cache: "no-store", signal: AbortSignal.timeout(3000) });
      if (!text.isConnected) stop(); // another request found out first
      else if (away || Date.now() - start > 15000) {
        stop();
        login();
      }
    } catch { away = true; }
    if (Date.now() - start > 120000) text.textContent = "It takes longer than usual. Look at the machine itself if you can. This page keeps trying.";
  }, 1500);
}

whenLost((why) => login(why));

if (await resume()) frame();
else login(exposed ? "The address had the token in it, and browsers remember addresses. Open this page without the part from the # sign on." : "");
