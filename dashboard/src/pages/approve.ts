import { isAdmin } from "../lib/access";
import {
  ApiError,
  api,
  type Department,
  type Machine,
  type MachinesResponse,
  type PairingRequest,
  type User,
} from "../lib/api";
import { fill, h, openDialog, toast } from "../lib/dom";
import { OS_LABEL, relativeTime } from "../lib/format";
import type { PageContext } from "../main";

/** Formats typing into "XXXX-XXXX" (letters and digits, upper case). */
function formatCode(raw: string): string {
  const clean = raw
    .toUpperCase()
    .replace(/[^A-Z0-9]/g, "")
    .slice(0, 8);
  return clean.length > 4 ? `${clean.slice(0, 4)}-${clean.slice(4)}` : clean;
}

/** How a machine a joining machine can take the place of is named in lists. */
function placeLabel(m: Machine): string {
  const state = m.removed_at !== null ? "removed" : m.revoked_at !== null ? "revoked" : "";
  const where = m.department?.name ?? "";
  const extra = [state, where].filter(Boolean).join(", ");
  return extra ? `${m.name} (${extra})` : m.name;
}

/** The machines a joining machine can take the place of: those the user manages. */
function placeOptions(machines: Machine[], none: string, chosen = ""): HTMLSelectElement {
  const select = h(
    "select",
    null,
    h("option", { value: "" }, none),
    machines.map((m) => h("option", { value: m.id }, placeLabel(m))),
  );
  select.value = chosen;
  return select;
}

export async function approvePage(ctx: PageContext) {
  const admin = isAdmin(ctx.me);
  // Admins approve into any department, or none; managers into theirs.
  const [{ departments: all }, { users }, { machines: allMachines }] = await Promise.all([
    api<{ departments: Department[] }>("/departments"),
    api<{ users: User[] }>("/users"),
    api<MachinesResponse>("/machines"),
  ]);
  // Machines a joining machine may take the place of (re-imaged, or set up
  // again): the ones this user manages, removed ones included.
  const places = allMachines
    .filter((m) => m.can_manage)
    .sort((a, b) => a.name.localeCompare(b.name, undefined, { sensitivity: "base" }));
  const placeName = (id: string) => places.find((m) => m.id === id)?.name ?? "";
  const departments = admin ? all : all.filter((d) => d.my_role === "manager");
  const department = h(
    "select",
    { "aria-describedby": "department-hint" },
    admin ? h("option", { value: "" }, "No department") : null,
    departments.map((d) => h("option", { value: d.id }, d.name)),
  );
  const owner = h("select", { "aria-describedby": "owner-hint" });
  /** The owners to offer: people with a role in the department, or anyone (admins, no department). */
  function fillOwners() {
    const keep = owner.value;
    const dep = department.value;
    // People with a role in the department, and admins (who can own any machine).
    const people = users.filter(
      (u) => dep === "" || u.role === "admin" || u.departments.some((d) => d.id === dep),
    );
    owner.replaceChildren(
      h("option", { value: "" }, "Nobody: a shared machine"),
      ...people.map((u) => h("option", { value: u.id }, u.username)),
    );
    owner.value = people.some((u) => u.id === keep) ? keep : "";
  }
  department.addEventListener("change", fillOwners);
  fillOwners();
  const code = h("input", {
    class: "code-input",
    autocomplete: "off",
    spellcheck: false,
    placeholder: "XXXX-XXXX",
    maxLength: 9,
    "aria-describedby": "code-hint",
  });
  code.addEventListener("input", () => {
    code.value = formatCode(code.value);
  });
  const name = h("input", { maxLength: 64, placeholder: "Keep the machine's own name" });
  const nameField = h(
    "label",
    null,
    "Name on the dashboard (optional)",
    h(
      "span",
      { class: "hint", id: "name-hint" },
      "Leave empty to use the name the machine suggested.",
    ),
    name,
  );
  const replaces = placeOptions(places, "Nothing: it joins as a new machine");
  replaces.setAttribute("aria-describedby", "replaces-hint");
  const replacesField = h(
    "label",
    null,
    "Takes the place of",
    h(
      "span",
      { class: "hint", id: "replaces-hint" },
      "For a machine the dashboard already has, such as one that was re-imaged or set up again: it keeps that machine's name, department, owner and history, and the old upload key stops working.",
    ),
    replaces,
  );
  const message = h("p", { class: "field-error", role: "alert" });
  const approve = h("button", { type: "submit", class: "primary" }, "Approve");
  const deny = h("button", { type: "button", class: "danger" }, "Deny");
  const pendingCard = h("section", { class: "card", "aria-labelledby": "pending-title" });

  const form = h(
    "form",
    { class: "form", novalidate: true },
    h(
      "label",
      null,
      "Code shown on the machine",
      h(
        "span",
        { class: "hint", id: "code-hint" },
        "Approve only codes you can see on your own machine's screen.",
      ),
      code,
    ),
    places.length > 0 ? replacesField : null,
    nameField,
    departments.length > 0 || !admin
      ? h(
          "label",
          { class: "new-machine-only" },
          "Department",
          h(
            "span",
            { class: "hint", id: "department-hint" },
            admin ? "Its managers and viewers will see it." : "One of the departments you manage.",
          ),
          department,
        )
      : null,
    h(
      "label",
      { class: "new-machine-only" },
      "Owner",
      h(
        "span",
        { class: "hint", id: "owner-hint" },
        "Who uses it. Owners always see their machines; members see only theirs.",
      ),
      owner,
    ),
    message,
    h("div", { class: "row" }, approve, deny),
  );

  // Taking a machine's place keeps its name, department and owner: hide those.
  nameField.classList.add("new-machine-only");
  const showNewMachineFields = () => {
    for (const field of form.querySelectorAll<HTMLElement>(".new-machine-only")) {
      field.hidden = replaces.value !== "";
    }
  };
  replaces.addEventListener("change", showNewMachineFields);

  async function decide(action: "approve" | "deny") {
    message.textContent = "";
    if (formatCode(code.value).length !== 9) {
      message.textContent = "Enter the 8-character code, like K7QX-82MD.";
      code.focus();
      return;
    }
    const body: Record<string, string | null> = { user_code: code.value };
    if (action === "approve" && replaces.value) {
      body.replaces = replaces.value;
    } else if (action === "approve") {
      if (name.value.trim()) body.name = name.value.trim();
      body.department_id = department.value || null;
      body.owner_id = owner.value || null;
    }
    approve.disabled = deny.disabled = true;
    try {
      const res = await api<{ name?: string }>(`/pairing/${action}`, { method: "POST", body });
      toast(
        action === "approve"
          ? body.replaces
            ? `Approved. It takes the place of ${res.name} and will start uploading in a moment.`
            : `Approved ${res.name}. It will start uploading in a moment.`
          : "Request denied",
      );
      form.reset();
      fillOwners();
      showNewMachineFields();
      await loadPending();
      ctx.refreshApprovals();
    } catch (e) {
      if (e instanceof ApiError && e.code === "not_found") {
        message.textContent =
          "No machine is waiting with that code. Codes expire after 10 minutes.";
      } else if (e instanceof ApiError && e.code === "name_taken") {
        message.textContent = `Another machine is already called "${e.body.name}". Enter a different name above.`;
        name.focus();
      } else if (e instanceof ApiError && e.code === "invalid_code") {
        message.textContent = "That doesn't look like a valid code.";
      } else if (e instanceof ApiError && e.code === "department_required") {
        message.textContent = "Choose one of the departments you manage.";
      } else if (e instanceof ApiError && e.code === "owner_not_in_department") {
        message.textContent = "The owner needs a role in the machine's department.";
      } else if (e instanceof ApiError && e.code === "already_replaced") {
        message.textContent =
          "Another approved machine is already taking that machine's place. Pick another, or none.";
        replaces.focus();
      } else if (e instanceof ApiError && e.code === "machine_not_found") {
        message.textContent = "That machine no longer exists. Reload the page.";
      } else {
        message.textContent = "Something went wrong. Try again.";
      }
    } finally {
      approve.disabled = deny.disabled = false;
    }
  }

  form.addEventListener("submit", (event) => {
    event.preventDefault();
    void decide("approve");
  });
  deny.addEventListener("click", () => void decide("deny"));

  // Machines that enrolled with a key: approved from this list.
  const enrolledCard = h("section", { class: "card stack", "aria-labelledby": "enrolled-title" });
  const selected = new Set<string>();
  /** Which machine each request takes the place of, if any. */
  const replacing = new Map<string, string>();
  let enrolled: PairingRequest[] = [];

  /** Asks which machine a request takes the place of. */
  async function choosePlace(r: PairingRequest) {
    const select = placeOptions(places, "Nothing: it joins as a new machine", replacing.get(r.id));
    const choice = await openDialog((close) =>
      h(
        "form",
        {
          class: "form",
          onsubmit: (event: Event) => {
            event.preventDefault();
            close(select.value || "none");
          },
        },
        h("h2", null, `What does ${r.machine_name} take the place of?`),
        h(
          "p",
          { class: "secondary" },
          "For a machine the dashboard already has, such as one that was re-imaged or set up again: it keeps that machine's name, department, owner and history, and the old upload key stops working once it's approved.",
        ),
        h("label", null, "Takes the place of", select),
        h(
          "div",
          { class: "row" },
          h("button", { type: "submit", class: "primary" }, "Done"),
          h("button", { type: "button", onclick: () => close() }, "Cancel"),
        ),
      ),
    );
    if (choice === undefined) return;
    if (choice === "none") replacing.delete(r.id);
    else {
      // A machine can take only one request's place.
      for (const [id, m] of replacing) if (m === choice) replacing.delete(id);
      replacing.set(r.id, choice);
    }
    drawEnrolled();
  }

  // While machines are being approved or denied: no second click, no redraws.
  let busy = false;

  async function decideMany(ids: string[], approve: boolean) {
    if (ids.length === 0 || busy) return;
    busy = true;
    drawEnrolled();
    const machines = (n: number) => `${n} machine${n === 1 ? "" : "s"}`;
    const verb = approve ? "Approved" : "Denied";
    // In batches the server accepts (it takes up to 500 ids, in a small body).
    const BATCH = 200;
    let decided = 0;
    let failed = false;
    for (let i = 0; i < ids.length; i += BATCH) {
      if (ids.length > BATCH) {
        toast(`${approve ? "Approving" : "Denying"}… ${i} of ${ids.length} done`);
      }
      const batch = ids.slice(i, i + BATCH);
      const taking = Object.fromEntries(
        batch.filter((id) => replacing.has(id)).map((id) => [id, replacing.get(id)]),
      );
      try {
        const res = await api<{ decided: number }>("/pairing/decide", {
          method: "POST",
          body:
            approve && Object.keys(taking).length > 0
              ? { ids: batch, approve, replaces: taking }
              : { ids: batch, approve },
        });
        decided += res.decided;
      } catch (e) {
        // not_found: none of these were still waiting (decided elsewhere, or expired).
        if (!(e instanceof ApiError && e.code === "not_found")) {
          failed = true;
          if (e instanceof ApiError && e.code === "already_replaced") {
            toast(
              `${placeName(String(e.body.machine_id))} is already being taken over by another approved machine. Pick another place for it.`,
            );
            busy = false;
            drawEnrolled();
            return;
          }
          break;
        }
      }
      for (const id of batch) {
        selected.delete(id);
        replacing.delete(id);
      }
    }
    if (failed) {
      toast(
        decided === 0
          ? `Couldn't ${approve ? "approve" : "deny"} the machines. Try again.`
          : `${verb} ${machines(decided)}, then something went wrong. The rest are still selected: try again.`,
      );
    } else {
      toast(
        approve
          ? `Approved ${machines(decided)}. ${decided === 1 ? "It starts" : "They start"} uploading at ${decided === 1 ? "its" : "their"} next sync.`
          : `Denied ${machines(decided)}`,
      );
    }
    busy = false;
    await loadPending().catch(() => drawEnrolled());
    ctx.refreshApprovals();
  }

  function drawEnrolled() {
    for (const id of [...selected]) if (!enrolled.some((r) => r.id === id)) selected.delete(id);
    for (const id of [...replacing.keys()]) {
      if (!enrolled.some((r) => r.id === id)) replacing.delete(id);
    }
    const count = selected.size;
    const all = h("input", {
      type: "checkbox",
      "aria-label": "Select every machine",
      checked: enrolled.length > 0 && count === enrolled.length,
      disabled: busy,
      onchange: () => {
        if (all.checked) for (const r of enrolled) selected.add(r.id);
        else selected.clear();
        drawEnrolled();
      },
    });
    all.indeterminate = count > 0 && count < enrolled.length;
    const approveButton = h(
      "button",
      {
        type: "button",
        class: "primary",
        disabled: busy || count === 0,
        onclick: () => void decideMany([...selected], true),
      },
      count > 0 ? `Approve ${count}` : "Approve",
    );
    const denyButton = h(
      "button",
      {
        type: "button",
        class: "danger",
        disabled: busy || count === 0,
        onclick: () => void decideMany([...selected], false),
      },
      count > 0 ? `Deny ${count}` : "Deny",
    );
    fill(
      enrolledCard,
      h(
        "div",
        { class: "card-head" },
        h(
          "div",
          null,
          h("h2", { id: "enrolled-title" }, "Joined with an enrollment key"),
          h(
            "p",
            null,
            "These machines asked to join with one of your enrollment keys. Approve them to let them upload; each request waits up to 30 days.",
          ),
        ),
      ),
      enrolled.length === 0
        ? h("p", { class: "muted" }, "No machines are waiting right now.")
        : [
            h("div", { class: "row" }, approveButton, denyButton),
            h(
              "div",
              { class: "table-wrap" },
              h(
                "table",
                null,
                h(
                  "thead",
                  null,
                  h(
                    "tr",
                    null,
                    h("th", { scope: "col", class: "check" }, all),
                    ["Name", "Department", "Owner", "Key", "System", "Asked"].map((t) =>
                      h("th", { scope: "col" }, t),
                    ),
                    places.length > 0 ? h("th", { scope: "col" }, "Takes the place of") : null,
                  ),
                ),
                h(
                  "tbody",
                  null,
                  enrolled.map((r) => {
                    const box = h("input", {
                      type: "checkbox",
                      "aria-label": `Select ${r.machine_name}`,
                      checked: selected.has(r.id),
                      disabled: busy,
                      onchange: () => {
                        if (box.checked) selected.add(r.id);
                        else selected.delete(r.id);
                        drawEnrolled();
                      },
                    });
                    return h(
                      "tr",
                      null,
                      h("td", { class: "check" }, box),
                      h("th", { scope: "row" }, r.machine_name),
                      h("td", null, r.department?.name ?? "None"),
                      h("td", null, r.owner?.username ?? "Shared"),
                      h("td", null, r.key?.name ?? ""),
                      h("td", null, `${OS_LABEL[r.os] ?? r.os} (${r.arch}), ${r.agent_version}`),
                      h(
                        "td",
                        { title: `Expires ${relativeTime(r.expires_at)}` },
                        relativeTime(r.created_at),
                      ),
                      places.length > 0
                        ? h(
                            "td",
                            null,
                            h(
                              "button",
                              {
                                type: "button",
                                class: "link",
                                disabled: busy,
                                "aria-label": `What ${r.machine_name} takes the place of`,
                                onclick: () => void choosePlace(r),
                              },
                              replacing.has(r.id)
                                ? placeName(replacing.get(r.id) ?? "")
                                : "A new machine",
                            ),
                          )
                        : null,
                    );
                  }),
                ),
              ),
            ),
          ],
    );
  }

  async function loadPending() {
    const { requests } = await api<{ requests: PairingRequest[] }>("/pairing");
    enrolled = requests.filter((r) => r.key !== null);
    drawEnrolled();
    if (!admin) return;
    const withCode = requests.filter((r) => r.key === null);
    pendingCard.replaceChildren(
      h(
        "div",
        { class: "card-head" },
        h(
          "div",
          null,
          h("h2", { id: "pending-title" }, "Waiting with a code"),
          h(
            "p",
            null,
            "For reference only. To approve, type the code from the machine's screen above.",
          ),
        ),
      ),
      withCode.length === 0
        ? h("p", { class: "muted" }, "No machines are waiting right now.")
        : h(
            "div",
            { class: "table-wrap" },
            h(
              "table",
              null,
              h(
                "thead",
                null,
                h(
                  "tr",
                  null,
                  ["Suggested name", "System", "Version", "From address", "Asked", "Expires"].map(
                    (t) => h("th", { scope: "col" }, t),
                  ),
                ),
              ),
              h(
                "tbody",
                null,
                withCode.map((r) =>
                  h(
                    "tr",
                    null,
                    h("th", { scope: "row" }, r.machine_name),
                    h("td", null, `${OS_LABEL[r.os] ?? r.os} (${r.arch})`),
                    h("td", null, r.agent_version),
                    h("td", { class: "mono" }, r.client_ip ?? "unknown"),
                    h("td", null, relativeTime(r.created_at)),
                    h("td", null, relativeTime(r.expires_at)),
                  ),
                ),
              ),
            ),
          ),
    );
  }

  ctx.main.append(
    h(
      "div",
      { class: "page-head" },
      h(
        "div",
        null,
        h("h1", null, "Approve a machine"),
        h(
          "p",
          null,
          "When you run ",
          h("code", null, "ccunified setup"),
          " on a new machine and choose to join this dashboard, it shows a code. Enter it here. Machines that joined with an enrollment key are listed below.",
        ),
      ),
    ),
    h("section", { class: "card" }, form),
    enrolledCard,
  );
  // Only admins see who is waiting with a code; managers approve the code they're given.
  if (admin) ctx.main.append(pendingCard);
  code.focus();
  await loadPending();
  const timer = window.setInterval(() => {
    if (document.visibilityState === "visible" && !busy) {
      void loadPending().catch(() => undefined);
    }
  }, 5000);
  return () => window.clearInterval(timer);
}
