// The frame of the pages, and the way in.
import { api, button, busy, drawing, error, field, h, logIn, logOut, resume, sign, watch, whenLost } from "./lib.js";
import { guestPage, guestsPage, newGuestPage } from "./guests.js";
import { consolePage } from "./console.js";
import { follow, transferList, volumesPage } from "./volumes.js";
import { machinePage } from "./machine.js";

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

const link = (text, href, what) => h("a", { href }, sign(what), text);
const nav = h("nav", { "aria-label": "Pages" }, link("Guests", "#/guests", "guests"), link("Volumes", "#/volumes", "volume"), link("Machine", "#/machine", "machine"));

// The mark is the head of a capybara with a tangerine on it, as on the icon.
const brand = () => h("div", { class: "brand" }, drawing("svg", { viewBox: "0 0 32 32", "aria-hidden": "true" },
  drawing("path", { "fill-rule": "evenodd", d: "M2 16.400c-.2-3.400 1.800-5.100 5-5.900 4-1 7.600-2.700 11.600-3-.5-2.300.6-4.200 2.500-4.200 2.200 0 3.400 2.300 2.800 4.700 3.900 1.900 6.100 6 6.100 11.500V28.500H14c.5-2 .4-3.200-.4-4.500-3.300-.2-6.900-.5-9.200-1.900C2.300 20.800 2.100 18.600 2 16.400zM15.600 12.400a1.500 1.500 0 1 0 3 0 1.500 1.500 0 1 0-3 0zM4.500 14.300a.9.900 0 1 0 1.800 0 .9.900 0 1 0-1.800 0z" }),
  drawing("circle", { cx: 12.5, cy: 4.6, r: 3.1 })), "Capybara OS");

function open() {
  leavePage();
  document.querySelectorAll("dialog").forEach((d) => d.close());
  const [, page, tab, title] = pages.find(([path]) => path.test(location.hash));
  const match = location.hash.match(pages.find(([path]) => path.test(location.hash))[0]);
  let name = match[1] || "";
  try { name = decodeURIComponent(name); } catch { /* it is no name of a guest then */ }
  document.title = `${title(name)} · Capybara OS`;
  for (const a of nav.children) a.textContent === tab ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current");
  const main = h("main", { id: "main", tabindex: "-1" });
  const old = document.querySelector("main");
  old.replaceWith(main);
  end = page(main, name, gone);
  if (page !== consolePage && page !== newGuestPage) main.focus({ preventScroll: true });
  scrollTo(0, 0);
}

function frame() {
  document.body.className = "inside-app";
  const name = h("span", { class: "hint" });
  api("GET", "/v1/machine").then((m) => { name.textContent = m.name; }).catch(() => {});
  document.body.replaceChildren(
    button("Skip to the page", () => document.querySelector("main").focus(), "skip"),
    h("header", { class: "side" }, brand(), nav, h("div", { class: "foot" }, h("span", { class: "badge" }, sign("machine")),
      h("div", {}, h("strong", {}, location.hostname), name), button(sign("out"), logOut, "only", { "aria-label": "Log out", title: "Log out" }))),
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
  // Two shapes behind the picture: one beside the form, one below it on a phone.
  const shape = (kind, box, d) => drawing("svg", { class: kind, viewBox: box, preserveAspectRatio: "none" }, drawing("path", { d }));
  document.body.replaceChildren(h("main", { id: "main", class: "front" }, brand(), content, h("div", { class: "art", "aria-hidden": "true" },
    shape("beside", "0 0 700 1000", "M330-10H710V1010H0C20 860 90 760 60 640 30 520 150 470 210 380 270 290 200 210 250 120 270 80 300 40 330-10z"),
    shape("below", "0 0 390 390", "M0 400V150C50 150 70 90 130 80 190 70 210 20 270 10 320 2 350 0 400 0V400z"),
    h("img", { src: "capybara.webp", alt: "", width: 800, height: 1208, draggable: "false" }))));
}

let rebooting = false;

function login(why = "") {
  if (rebooting) why = "The machine is back. Please log in again.";
  rebooting = false;
  document.title = "Log in · Capybara OS";
  const password = h("input", { type: "password", name: "password", required: true, autocomplete: "current-password", autocapitalize: "off", spellcheck: "false" });
  const problem = h("div", {}, why && h("p", { class: "notice", role: "status" }, why));
  const go = h("button", { type: "submit", class: "primary" }, "Log in", sign("on"));
  only(h("form", {
    class: "login", method: "post",
    onsubmit: (e) => {
      e.preventDefault();
      busy(go, async () => {
        try {
          await logIn(password.value);
          frame();
        } catch (e) {
          problem.replaceChildren(error(e.message));
          password.select();
        }
      });
    },
  }, h("h1", {}, "Room for every guest."),
  problem,
  // For the browser's own store of passwords.
  h("input", { type: "text", name: "username", autocomplete: "username", value: "root", hidden: true, readonly: true }),
  field("Password", password, ["You chose it when the machine first started. Forgotten? Type ", h("code", {}, "password"), " on the machine to set a new one."]), go));
  password.focus();
}

// gone waits for the machine to come back after a reboot.
function gone(reboot) {
  if (!reboot) return only(h("div", { class: "login" }, h("h1", {}, "Good night."), h("p", {}, "The machine is powering off. You can close this page.")));
  const text = h("p", { role: "status" }, "This usually takes less than a minute.");
  only(h("div", { class: "login" }, h("h1", {}, "Be right back."), h("p", {}, "The machine is restarting."), text));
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
    if (Date.now() - start > 120000) text.textContent = "This is taking longer than usual. Have a look at the machine if you can. This page keeps trying.";
  }, 1500);
}

whenLost((why) => login(why));

if (await resume()) frame();
else login();
