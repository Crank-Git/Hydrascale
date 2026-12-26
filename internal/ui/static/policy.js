// The policy view: the tailnet list, the document editor, and the states that the daemon
// reports.
//
// The upstream policy is the access policy that a control server holds. A local rule
// controls what this host forwards; an upstream policy controls what every device of the
// tailnet reaches. The view states that difference above the editor, because a warning
// comes before the step that it applies to. See FR-policy-28.
//
// The model holds the document that the daemon reported and the text of the operator. The
// difference between the two is the edit, which FR-policy-24 states.
//
// One entry holds one stage, and the stage is the whole state of the two actions. The
// stages are read, validating, validated, validate-failed, validate-error, pushing, pushed,
// conflict, and push-failed. The stage validate-error names a request that failed, so the
// control server checked no document. Push is enabled in the stage validated and in no other stage, therefore
// FR-policy-25 reads from one value rather than from two values that disagree. Every edit
// returns the entry to the stage read, which the behaviour rule of
// features/08-upstream-policy.md requires.
//
// The poll layer holds no policy route, because GET /api/policy/{id} reaches the control
// server and the control server rate-limits. The view therefore reads the list when the
// declared tailnets change, and it reads one document per selection. It starts no timer.
//
// Every function above the drawing section is pure, or it takes its transport as an
// argument, so internal/ui/jstest asserts it under Node with no browser and no network.

import { registerView, requestJSON } from "./app.js";

/** The route that lists every tailnet with its control server kind. */
export const POLICY_ROUTE = "/api/policy";

/** The one sentence that this view carries and no other view does. FR-policy-28. */
export const EVERY_DEVICE_STATEMENT =
  "A policy change affects every device in the tailnet, not only this host.";

/**
 * The two sentences that come before the push action.
 *
 * A push writes the document that every device in the tailnet reads, therefore the copy
 * names the exact effect and it states what survives. The console shows it beside the
 * action and not only in the heading of the view.
 */
export const PUSH_STATEMENT = {
  effect: "Push replaces the policy document of the control server, and it changes what every device in the tailnet reaches.",
  survives: "The local rule set of this host does not change, because the two systems are independent.",
};

/**
 * The status that the daemon returns when the control server reports a conflict.
 *
 * The Tailscale control server and a Headscale 0.30 control server return HTTP 412 when the
 * If-Match value does not match their ETag value, and internal/api/policy.go maps that to
 * HTTP 409. The console reads this
 * status, because a message is text for a person and the status is the value that the
 * daemon owns. See FR-policy-18.
 */
export const CONFLICT_STATUS = 409;

/** The text of policy.ErrHeadscaleFileMode that names the mode a write needs. */
const FILE_MODE_MARKER = 'policy.mode: "database"';

/** esc states a value that the daemon reported as text that an XML parser accepts. */
function esc(value) {
  return String(value === null || value === undefined ? "" : value)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

/** policyDocumentRoute returns the route of one policy document. */
export function policyDocumentRoute(id) {
  return `${POLICY_ROUTE}/${encodeURIComponent(id)}`;
}

/** policyValidateRoute returns the route that checks one document and writes nothing. */
export function policyValidateRoute(id) {
  return `${policyDocumentRoute(id)}/validate`;
}

/** policySectionsRoute returns the route that parses one document into its sections. */
export function policySectionsRoute(id) {
  return `${policyDocumentRoute(id)}/sections`;
}

/** policySectionsEditRoute returns the route that applies one edit to a section. */
export function policySectionsEditRoute(id) {
  return `${policyDocumentRoute(id)}/sections/edit`;
}

// ---------------------------------------------------------------------------
// Groups, Hosts, Tag owners, and IP sets (#315)
// ---------------------------------------------------------------------------

/**
 * The four named-set sections that FR-vacl-4 and FR-vacl-5 draw, in nav order. hosts
 * maps an alias to one address, so scalar reads true; every other section maps a name
 * to a member list, so scalar reads false.
 */
export const NAMED_SET_SECTIONS = [
  { key: "groups", label: "Groups", scalar: false },
  { key: "hosts", label: "Hosts", scalar: true },
  { key: "tagOwners", label: "Tag owners", scalar: false },
  { key: "ipsets", label: "IP sets", scalar: false },
];

/**
 * REFERENCE_CHECKED_SECTIONS lists the named-set section that FR-vacl-6 checks for a
 * referencing rule before it stages a removal: a group and a tag, and no other section.
 */
const REFERENCE_CHECKED_SECTIONS = new Set(["groups", "tagOwners"]);

/**
 * HEADSCALE_UNSUPPORTED_SECTIONS lists the section key that a Headscale control server
 * does not support, per FR-vacl-19 and FR-vadv-11, confirmed against
 * `docs/ref/policy.md` at Headscale tag v0.29.3. ipsets hides its entries behind the
 * reason; postures keeps its entries visible and read-only beside the reason, per
 * FR-vadv-11's rule that a read-only section never hides an entry.
 */
const HEADSCALE_UNSUPPORTED_SECTIONS = new Set(["ipsets", "postures"]);

/**
 * unsupportedSectionMarkup returns the reason that this tailnet's control server does
 * not support one section, per FR-vacl-19. It replaces the section's editor, in the
 * manner of the mockup's `unsup` region. The visual editor changes nothing in that
 * section, and it never removes it; Text stays the way to read or change it.
 */
function unsupportedSectionMarkup(label) {
  return (
    `<div class="unsup">` +
    `<span class="dot warn"></span>` +
    `<p class="note">This tailnet uses a Headscale control server, which does not ` +
    `support ${esc(label)}. Use Text to read or change this section. The visual editor ` +
    `makes no change to it.</p>` +
    `</div>`
  );
}

/**
 * namedSetEntries returns one [key, value] pair per entry of a named-set section, in
 * sorted order, so that the list draws in the same order on every render.
 */
export function namedSetEntries(sections, section) {
  const value = (sections && sections[section]) || {};
  return Object.keys(value)
    .sort()
    .map((key) => [key, value[key]]);
}

/**
 * aclField returns the field name that one acls entry uses for its sources or for its
 * destinations. Tailscale still accepts the older names users and ports in place of src
 * and dst, so an entry that holds the older name alone keeps it across an edit.
 */
function aclField(entry, name) {
  const older = { src: "users", dst: "ports" }[name];
  return !Array.isArray(entry[name]) && Array.isArray(entry[older]) ? older : name;
}

/** aclList returns the source list or the destination list of one acls entry, and an empty
 *  list for an entry that states none. name is src or dst. */
function aclList(entry, name) {
  const value = entry && entry[aclField(entry, name)];
  return Array.isArray(value) ? value : [];
}

/** ruleEndpoints returns the src list and the dst list of one acls or grants entry. */
function ruleEndpoints(rule) {
  return { src: aclList(rule, "src"), dst: aclList(rule, "dst") };
}

/**
 * referencingRules returns one entry per acls or grants rule of sections that names
 * name in its src list or its dst list. FR-vacl-6 states this before the visual editor
 * stages a removal, so the operator sees which rule references the name before the
 * name is gone.
 */
export function referencingRules(sections, name) {
  const found = [];
  const scan = (section, rules) => {
    for (const rule of rules || []) {
      const { src, dst } = ruleEndpoints(rule || {});
      if (src.includes(name) || dst.includes(name)) {
        found.push({ section, src: src.join(", "), dst: dst.join(", ") });
      }
    }
  };
  scan("acls", sections && sections.acls);
  scan("grants", sections && sections.grants);
  return found;
}

/**
 * referencingSentence states which rule references a name that the operator is about
 * to remove, per FR-vacl-6. It names the source and the destination of every rule word
 * for word, because those values come from the document and .claude/rules/ste.md
 * treats a document value as evidence.
 */
export function referencingSentence(rules) {
  if (rules.length === 0) {
    return "";
  }
  const list = rules.map((rule) => `${rule.section}: ${rule.src} to ${rule.dst}`).join("; ");
  const lead = rules.length === 1 ? "One rule references this entry" : `${rules.length} rules reference this entry`;
  return `${lead}: ${list}. Removing the entry does not remove the rule.`;
}

/** messageOf returns the message that a rejected request stated, word for word. */
function messageOf(err) {
  return err && err.message ? err.message : String(err);
}

/**
 * lineNumberOf returns the line number that one error names, and null for an error that
 * names none.
 *
 * The control servers state a line in two shapes: "line 12" and "policy.hujson:7:3". The
 * function reads both, and it changes no character of the message. See FR-policy-26.
 */
function lineNumberOf(message) {
  const named = /\bline (\d+)/i.exec(message);
  if (named) {
    return Number(named[1]);
  }
  const positional = /:(\d+):\d+/.exec(message);
  if (positional) {
    return Number(positional[1]);
  }
  return null;
}

/**
 * validateErrors returns one entry per error of a validate result.
 *
 * result is the field result of POST /api/policy/{id}/validate, which holds the answer of
 * the control server word for word. A Tailscale answer is JSON that carries the field
 * message, and a Headscale answer is the message of the daemon. validateErrors takes the
 * message of the JSON answer when the answer holds one, and the whole text otherwise. It
 * returns one entry per line, each with its line number and its message word for word.
 */
export function validateErrors(result) {
  const text = String(result === null || result === undefined ? "" : result).trim();
  if (text === "") {
    return [];
  }
  return statedMessage(text)
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "")
    .map((message) => ({ line: lineNumberOf(message), message }));
}

/** statedMessage returns the field message of a JSON answer, or the whole text. */
function statedMessage(text) {
  try {
    const parsed = JSON.parse(text);
    if (parsed && typeof parsed.message === "string" && parsed.message !== "") {
      return parsed.message;
    }
  } catch {
    return text;
  }
  return text;
}

/**
 * policyRows returns one row per tailnet of GET /api/policy.
 *
 * body is the answer of the route and selectedId is the identifier that the operator
 * selected. A row states the credential state as a tone and a lowercase word, and reason
 * holds the message of the daemon word for word.
 */
export function policyRows(body, selectedId) {
  const tailnets = (body && body.tailnets) || [];
  return tailnets.map((tailnet) => {
    let tone = "ok";
    let word = "read and write";
    if (!tailnet.credential_present) {
      // A credential is optional: the tailnet runs and reaches its peers without one, and
      // only this view needs it. An absent credential is therefore a quiet state, and a
      // red dot in this console always means a fault.
      tone = "";
      word = "no credential";
    } else if (tailnet.credential_state === "rejected") {
      // The tailnet holds a credential that the control server takes for no request. The
      // state read `read and write` before, because the row states the presence of a
      // credential and a present credential that works for nothing looks the same.
      // See issue #276.
      tone = "crit";
      word = "credential rejected";
    } else if (!tailnet.write_available) {
      tone = "warn";
      word = "read only";
    }
    return {
      id: tailnet.id,
      kind: tailnet.kind,
      tone,
      word,
      reason: tailnet.reason || "",
      selected: tailnet.id === selectedId,
    };
  });
}

/**
 * policyListMarkup returns the list of tailnets. Every row reaches focus by keyboard.
 *
 * A row states the identifier, the control server kind, and the credential state. The
 * reason of the daemon is a paragraph, so the editor region of the selected tailnet
 * states it and the list keeps one line for each tailnet.
 */
export function policyListMarkup(rows) {
  const lines = rows.map((row) =>
    `<div class="pol-row" role="option" data-id="${esc(row.id)}" aria-selected="${row.selected ? "true" : "false"}" tabindex="0">` +
    `<span class="pol-id mono">${esc(row.id)}</span>` +
    `<span class="pol-kind mono">${esc(row.kind)}</span>` +
    `<span class="pol-state"><span class="dot ${esc(row.tone)}"></span><span class="pol-word">${esc(row.word)}</span></span>` +
    `</div>`,
  );
  return (
    `<section class="frame pol-listframe"><div class="frame-head"><h2 class="frame-title">Tailnets</h2></div>` +
    `<div class="pol-list" role="listbox" aria-label="Tailnets">${lines.join("")}</div></section>`
  );
}

/**
 * emptyStatement returns what would fill the view, and an empty string when the daemon
 * reports a tailnet. FR-console-17.
 */
export function emptyStatement(body) {
  if (policyRows(body, null).length > 0) {
    return "";
  }
  return "The daemon declares no tailnet. Add one, and this view lists it with its control server kind and its credential state.";
}

/**
 * readFailure classifies the message that a failed read returned.
 *
 * message is the message of the daemon word for word. readFailure returns the kind of the
 * failure and the sentence that comes before the message. It rewrites no message, because
 * the message names the address, the status, and the reason.
 */
export function readFailure(message) {
  const text = String(message === null || message === undefined ? "" : message);
  if (text.includes(FILE_MODE_MARKER)) {
    return {
      kind: "file-mode",
      sentence: "This tailnet is read only. The control server runs the file policy mode.",
    };
  }
  if (text.includes("has no") && text.includes("credential")) {
    return {
      kind: "no-credential",
      sentence: "This tailnet needs a credential before the console reads its policy document.",
    };
  }
  // The daemon writes the status of each answer that is not a success in this form.
  if (text.includes("failed with HTTP 401")) {
    return { kind: "credential-refused", sentence: "The control server refused the credential." };
  }
  if (text.includes("failed with HTTP ")) {
    return { kind: "error-answer", sentence: "The control server answered with an error." };
  }
  return { kind: "unreachable", sentence: "The control server did not answer." };
}

/**
 * editorModel returns what the editor region draws for one identifier.
 *
 * state is the model that createPolicyState returned and id is the selected identifier, or
 * null. The state field names one of unselected, no-credential, loading, document,
 * read-only, and failed. Each one reads a value that the daemon reported.
 * The stage field names the stage of the two actions, and the result field holds the
 * answer of the last action word for word. The testsFailed field is true when an
 * assertion of the document failed. The result region states that reason apart from a
 * document error, per FR-vadv-16. The warning field is true when the control server
 * accepted the document and it stated a warning, per FR-vadv-18 and FR-vadv-19.
 */
export function editorModel(state, id) {
  if (!id) {
    return { id: "", state: "unselected", stage: "read", result: "", testsFailed: false, warning: false, lines: 0, text: "", edited: false, readOnly: true, etag: "", detail: "", sentence: "" };
  }

  const row = state.rows().find((entry) => entry.id === id);
  const held = state.entry(id);
  const model = {
    id,
    kind: row ? row.kind : "",
    state: "loading",
    stage: held.stage,
    result: held.result,
    testsFailed: held.testsFailed,
    warning: held.warning,
    lines: 0,
    text: held.text,
    edited: held.text !== held.base,
    readOnly: true,
    etag: held.etag,
    detail: held.error,
    sentence: "",
    sections: held.sections,
    // The reason of a credential that the control server rejected. The list keeps one
    // line for each tailnet, so the editor region of the selection states the reason.
    rejection: row && row.word === "credential rejected" ? row.reason : "",
  };

  if (row && row.word === "no credential") {
    model.state = "no-credential";
    model.detail = row.reason;
    model.sentence = "This tailnet needs a credential before the console reads its policy document.";
    return model;
  }
  if (held.error) {
    const failure = readFailure(held.error);
    model.state = failure.kind === "file-mode" ? "read-only" : "failed";
    model.sentence = failure.sentence;
    return model;
  }
  if (!held.loaded) {
    model.sentence = "The console reads the policy document from the control server.";
    return model;
  }

  model.state = "document";
  // The editor takes no edit while the push runs, because the control server holds the
  // text of that request and an edit would then cover a document that no push carried.
  model.readOnly = !held.writeAvailable || held.stage === "pushing";
  model.lines = held.text.split("\n").length;
  if (!held.writeAvailable) {
    const failure = readFailure(held.writeReason);
    model.sentence = failure.kind === "file-mode"
      ? failure.sentence
      : "This tailnet is read only. The daemon reports no write availability for its control server.";
    model.detail = held.writeReason;
  }
  return model;
}

/**
 * toggleModel returns the state of the Visual/Text control of the header, per
 * FR-vacl-1.
 *
 * id is the identifier that the operator selected. The Visual control stays present
 * and it disables only while the last attempt to parse the staged text failed, per
 * FR-vacl-2: sectionsError then names the parse error, and view stays "text" because
 * the visual editor cannot draw a document it cannot parse.
 */
export function toggleModel(state, id) {
  const entry = state.entry(id);
  return {
    view: entry.view,
    visualDisabled: entry.sectionsError !== "",
    error: entry.sectionsError,
    sections: entry.sections,
    nav: entry.nav,
    pendingRemoval: entry.pendingRemoval,
    baseSections: entry.baseSections,
    testsPending: entry.testsPending,
    testsAnswer: entry.testsAnswer,
  };
}

/**
 * toggleMarkup returns the Visual/Text control, and the parse error beside it.
 *
 * toggle is the value that toggleModel returned. The parse error reaches the screen
 * word for word, because .claude/rules/ste.md treats an error message as evidence, and
 * it names the line and the column that internal/policy.Parse returns per FR-model-4.
 */
export function toggleMarkup(toggle) {
  const visualSelected = toggle.view === "visual";
  const error = toggle.error ? `<p class="note pol-parse-error mono">${esc(toggle.error)}</p>` : "";
  return (
    `<span class="seg" role="tablist" aria-label="Editor view">` +
    `<button type="button" role="tab" aria-selected="${visualSelected}" data-view="visual"${toggle.visualDisabled ? " disabled" : ""}>Visual</button>` +
    `<button type="button" role="tab" aria-selected="${!visualSelected}" data-view="text">Text</button>` +
    `</span>` +
    error
  );
}

/**
 * NAMED_SET_LABELS names the singular word of each named-set section, because the
 * staged summary states a count in front of it. FR-vacl-14.
 */
const NAMED_SET_LABELS = {
  groups: "group",
  hosts: "host",
  tagOwners: "tag owner",
  ipsets: "IP set",
};

/** pluralWord adds an s to label, and states label unchanged for a count of one. */
function pluralWord(label, n) {
  return n === 1 ? label : `${label}s`;
}

/** memberListOf returns value as a list: a host's value is one address, and every other
 *  named-set section's value is already a list. */
function memberListOf(value) {
  return Array.isArray(value) ? value : [value];
}

/**
 * namedSetDiffLines returns one line per section-level change between before and after,
 * for one named-set section (Groups, Hosts, Tag owners, or IP sets), per FR-vacl-14.
 *
 * before and after are the section's object, name mapped to its member list (or, for
 * Hosts, to its one address). A name that after holds and before does not is added; a
 * name that before holds and after does not is removed; a name that both hold with a
 * changed member list states how many members joined and how many left.
 */
function namedSetDiffLines(label, before, after) {
  const beforeNames = Object.keys(before || {});
  const afterNames = Object.keys(after || {});
  const added = afterNames.filter((name) => !beforeNames.includes(name));
  const removed = beforeNames.filter((name) => !afterNames.includes(name));
  const lines = [];
  if (added.length > 0) {
    lines.push(`${added.length} ${pluralWord(label, added.length)} added`);
  }
  if (removed.length > 0) {
    lines.push(`${removed.length} ${pluralWord(label, removed.length)} removed`);
  }
  for (const name of afterNames) {
    if (!beforeNames.includes(name)) {
      continue;
    }
    const beforeMembers = memberListOf(before[name]);
    const afterMembers = memberListOf(after[name]);
    if (JSON.stringify(beforeMembers) === JSON.stringify(afterMembers)) {
      continue;
    }
    const joined = afterMembers.filter((member) => !beforeMembers.includes(member));
    const left = beforeMembers.filter((member) => !afterMembers.includes(member));
    if (joined.length > 0) {
      lines.push(`${joined.length} ${pluralWord("member", joined.length)} added to ${label} ${name}`);
    }
    if (left.length > 0) {
      lines.push(`${left.length} ${pluralWord("member", left.length)} removed from ${label} ${name}`);
    }
    if (joined.length === 0 && left.length === 0) {
      lines.push(`${label} ${name} changed`);
    }
  }
  return lines;
}

/**
 * ruleIdentity returns the key that names one rule across a document edit, with its
 * ports removed, so a port edit of the same source and the same destination reads as
 * one changed rule and not as one added rule and one removed rule.
 */
function ruleIdentity(entry, section) {
  const src = [...aclList(entry, "src")].sort();
  const dst = section === "acls"
    ? [...new Set(aclList(entry, "dst").map(destHost))].sort()
    : [...((entry && entry.dst) || [])].sort();
  return JSON.stringify({ src, dst });
}

/** ruleEffectivePorts returns the port count of one rule, and Infinity for a rule that
 *  allows every port, so a comparison against another rule's count reads correctly. */
function ruleEffectivePorts(ports) {
  return ports.length === 0 ? Infinity : ports.length;
}

/** rulePortsWord names one port count, matching RULE_ALL_PORTS for a count of zero. */
function rulePortsWord(n) {
  const words = [RULE_ALL_PORTS, "one port", "two ports", "three ports"];
  return n < words.length ? words[n] : `${n} ports`;
}

/**
 * ruleDiffLines returns one line per section-level change between before and after, for
 * one rule section (acls or grants), per FR-vacl-14.
 */
function ruleDiffLines(before, after, section) {
  const portsOf = section === "acls" ? aclPortsOf : grantPortsOf;
  const beforeByKey = new Map(before.map((entry) => [ruleIdentity(entry, section), entry]));
  const afterByKey = new Map(after.map((entry) => [ruleIdentity(entry, section), entry]));
  let added = 0;
  let removed = 0;
  const changed = [];
  for (const [key, entry] of afterByKey) {
    const prior = beforeByKey.get(key);
    if (!prior) {
      added += 1;
      continue;
    }
    const beforePorts = portsOf(prior);
    const afterPorts = portsOf(entry);
    if (JSON.stringify(beforePorts) === JSON.stringify(afterPorts)) {
      continue;
    }
    const beforeCount = ruleEffectivePorts(beforePorts);
    const afterCount = ruleEffectivePorts(afterPorts);
    const verb = afterCount > beforeCount ? "widened" : afterCount < beforeCount ? "narrowed" : "changed";
    changed.push(`1 rule ${verb} to ${rulePortsWord(afterPorts.length)}`);
  }
  for (const key of beforeByKey.keys()) {
    if (!afterByKey.has(key)) {
      removed += 1;
    }
  }
  const lines = [];
  if (added > 0) {
    lines.push(`${added} ${pluralWord("rule", added)} added`);
  }
  if (removed > 0) {
    lines.push(`${removed} ${pluralWord("rule", removed)} removed`);
  }
  return [...lines, ...changed];
}

/**
 * diffSummary returns one line per section-level change between the document the
 * console last read and the staged document, per FR-vacl-14.
 *
 * sections is the answer of POST .../sections for the staged text, and baseSections is
 * the answer for the document the console read; #316 and #317 already hold both to draw
 * the matrix and the rule list, so diffSummary reads no new state. baseSections is null
 * before the console holds the sections of the read document, and diffSummary states no
 * line then, because it has nothing to compare the staged sections against.
 */
export function diffSummary(sections, baseSections) {
  if (!sections || !baseSections) {
    return [];
  }
  const lines = [];
  for (const [key, label] of Object.entries(NAMED_SET_LABELS)) {
    lines.push(...namedSetDiffLines(label, baseSections[key], sections[key]));
  }
  lines.push(...ruleDiffLines(baseSections.acls || [], sections.acls || [], "acls"));
  lines.push(...ruleDiffLines(baseSections.grants || [], sections.grants || [], "grants"));
  return lines;
}

/**
 * diffbarMarkup returns the staged summary region, per FR-vacl-14. summary is the value
 * that diffSummary returned. The region draws nothing while summary holds no line,
 * because a staged count of zero states nothing new above the section nav.
 */
function diffbarMarkup(summary) {
  if (summary.length === 0) {
    return "";
  }
  return (
    `<div class="diffbar">` +
    `<span class="n mono">${summary.length}</span>` +
    `<span>staged edits: ${esc(summary.join(", "))}</span>` +
    `</div>`
  );
}

/**
 * visualMarkup returns the visual editor region, drawn from the sections that the
 * daemon parsed out of the staged text.
 *
 * nav names which named-set section (Groups, Hosts, Tag owners, IP sets) the section
 * nav shows below the counts, per FR-vacl-5; an empty nav shows the counts alone.
 * features/12-visual-acl-editor.md's sibling issue #316 builds the matrix and the rule
 * list, which the Rules row states the count of but does not open. The opaque keys
 * reach the screen once, per FR-vacl-18, so the operator knows to use Text for them.
 * The staged summary draws above the section nav, per FR-vacl-14 and the mockup's
 * diffbar region.
 *
 * kind is the tailnet's control server kind. A Headscale control server does not
 * support IP sets, so the IP sets section shows the reason in place of its editor
 * instead of the entry list, per FR-vacl-19.
 *
 * testsRun holds the state of the Tests section's Run action: {pending, answer}, where
 * answer is the last POST /api/policy/{id}/validate answer, or null before a run. The
 * Tests section reads it alone; no other section uses it. See FR-vadv-13.
 */
export function visualMarkup(sections, nav = "", pendingRemoval = null, baseSections = null, kind = "", testsRun = null, readOnly = false) {
  if (!sections) {
    return `<div class="pol-visual"></div>`;
  }
  const count = (value) => (Array.isArray(value) ? value.length : Object.keys(value || {}).length);
  const rows = [
    ["groups", "Groups", count(sections.groups)],
    ["hosts", "Hosts", count(sections.hosts)],
    ["tagOwners", "Tag owners", count(sections.tagOwners)],
    ["ipsets", "IP sets", count(sections.ipsets)],
    ["rules", "Rules", count(sections.acls) + count(sections.grants)],
    ["ssh", "SSH access", count(sections.ssh)],
    ["autoApprovers", "Auto-approvers", autoApproversCount(sections.autoApprovers)],
    ["nodeAttrs", "Node attributes", count(sections.nodeAttrs)],
    ["postures", "Postures", count(sections.postures)],
    ["tests", "Tests", count(sections.tests) + count(sections.sshTests)],
  ];
  // The ten sections sit in one grid of cells, so the counts read as one table and the
  // section that the operator opens sits directly below them.
  const items =
    `<div class="pol-sections" role="group" aria-label="Sections">` +
    rows.map(([key, label, n]) => namedSetNavRowMarkup(key, label, n, nav)).join("") +
    `</div>`;
  const opaque = sections.opaque_keys && sections.opaque_keys.length
    ? `<p class="note">Use Text to read or change ${esc(sections.opaque_keys.join(", "))}.</p>`
    : "";
  const diffbar = diffbarMarkup(diffSummary(sections, baseSections));
  // Rules is the home section: an unset nav (the empty string) draws the matrix and the
  // rule list together, the same as a nav explicitly set to "rules", so that pair stays
  // the view the operator reaches before any nav row is clicked. #316 owns the matrix
  // and #317 owns the rule list beneath it; #315 owns the four named-set entry lists
  // that a click on Groups, Hosts, Tag owners, or IP sets swaps in instead. SECTION_MARKUP
  // dispatches the nine remaining sections, per the batch cross-check of #320: #321 builds
  // ssh, and #322 to #325 each replace one placeholder with a built section.
  const activeNav = nav || "rules";
  const body = activeNav === "rules"
    ? matrixMarkup(matrixModel(sections)) + ruleListMarkup(ruleRows(sections, baseSections), allowsByDefault(sections))
    : sectionBodyMarkup(activeNav, sections, pendingRemoval, kind, testsRun);
  // A disabled fieldset disables every control inside it, so no section needs a rule of
  // its own for a document that takes no edit. The section nav stays outside.
  const region = readOnly ? `<fieldset class="pol-fixed" disabled>${body}</fieldset>` : body;
  return `<div class="pol-visual">${diffbar}${items}${opaque}${region}</div>`;
}

/** autoApproversCount returns the entry count of the autoApprovers section: one per
 *  route CIDR, one per service, and one per exit node approver, per FR-vadv-2, FR-vadv-6,
 *  and FR-vadv-21. */
function autoApproversCount(autoApprovers) {
  const routes = (autoApprovers && autoApprovers.routes) || {};
  const exitNode = (autoApprovers && autoApprovers.exitNode) || [];
  const services = (autoApprovers && autoApprovers.services) || {};
  return Object.keys(routes).length + Object.keys(services).length + exitNode.length;
}

/**
 * SECTION_MARKUP maps a section-nav key to the function that draws its body, covering
 * every key but "rules", which visualMarkup draws directly. This is the shared choke
 * point that the batch cross-check of #320 named: #321 builds ssh, and #322 to #325
 * each replace one placeholder entry alone, without touching this map's shape.
 */
const SECTION_MARKUP = {
  groups: (sections, pendingRemoval, kind) => namedSetSectionMarkup(sections, "groups", pendingRemoval, kind),
  hosts: (sections, pendingRemoval, kind) => namedSetSectionMarkup(sections, "hosts", pendingRemoval, kind),
  tagOwners: (sections, pendingRemoval, kind) => namedSetSectionMarkup(sections, "tagOwners", pendingRemoval, kind),
  ipsets: (sections, pendingRemoval, kind) => namedSetSectionMarkup(sections, "ipsets", pendingRemoval, kind),
  ssh: (sections) => sshSectionMarkup(sections),
  autoApprovers: (sections) => autoApproversSectionMarkup(sections),
  nodeAttrs: (sections) => nodeAttrsSectionMarkup(sections),
  postures: (sections, pendingRemoval, kind) => posturesSectionMarkup(sections, kind),
  tests: (sections, pendingRemoval, kind, testsRun) => testsSectionMarkup(sections, testsRun),
};

/** sectionBodyMarkup draws the body of one non-Rules section of the section nav,
 *  through SECTION_MARKUP. It draws the placeholder for a nav value SECTION_MARKUP
 *  holds no function for, so an unknown nav never crashes the view. */
function sectionBodyMarkup(nav, sections, pendingRemoval, kind, testsRun) {
  const draw = SECTION_MARKUP[nav] || placeholderSectionMarkup;
  return draw(sections, pendingRemoval, kind, testsRun);
}

/**
 * placeholderSectionMarkup states that a section this epic named in the section nav is
 * not yet built, per the batch cross-check of #320. It changes nothing and it never
 * crashes; Text stays the way to read or change the section until its issue lands.
 */
function placeholderSectionMarkup() {
  return (
    `<div class="unsup">` +
    `<span class="dot warn"></span>` +
    `<p class="note">This section is not yet built. Use Text to read or change it.</p>` +
    `</div>`
  );
}

/** namedSetNavRowMarkup returns one row of the section nav. Every row, Rules included,
 *  opens the region below the counts: Rules opens the matrix, and the other four open
 *  their named-set entry list. */
function namedSetNavRowMarkup(key, label, count, nav) {
  const selected = key === (nav || "rules");
  return (
    `<div class="setrow${selected ? " selected" : ""}" role="button" tabindex="0" data-nav="${esc(key)}" aria-selected="${selected}">` +
    `<span class="name">${esc(label)}</span><span class="mono">${count}</span></div>`
  );
}

/**
 * namedSetSectionMarkup returns the entry list of one named-set section, per
 * FR-vacl-4 and FR-vacl-5. Every entry offers Rename and Remove; a list-shaped section
 * (every one but Hosts) also offers a member to add and a member to remove.
 */
function namedSetSectionMarkup(sections, section, pendingRemoval, kind) {
  const config = NAMED_SET_SECTIONS.find((one) => one.key === section);
  if (kind === "headscale" && HEADSCALE_UNSUPPORTED_SECTIONS.has(section)) {
    return unsupportedSectionMarkup(config.label);
  }
  const entries = namedSetEntries(sections, section);
  const rows = entries
    .map(([key, value]) => namedSetEntryMarkup(section, key, value, config.scalar, pendingRemoval))
    .join("");
  const empty = entries.length === 0 ? `<p class="note">This section holds no entry.</p>` : "";
  const addFields = config.scalar
    ? `<input type="text" class="field mono" data-add-key placeholder="alias" aria-label="New ${esc(config.label)} alias">` +
      `<input type="text" class="field mono" data-add-value placeholder="address" aria-label="New ${esc(config.label)} address">`
    : `<input type="text" class="field mono" data-add-key placeholder="name" aria-label="New ${esc(config.label)} name">` +
      `<input type="text" class="field mono" data-add-value placeholder="member, member" aria-label="New ${esc(config.label)} members">`;
  return (
    `<div class="setlist" data-section="${esc(section)}">${rows}${empty}` +
    `<div class="setadd">${addFields}<button type="button" class="btn" data-act="add-set">Add</button></div>` +
    `</div>`
  );
}

/** namedSetEntryMarkup returns one entry of a named-set section: its key, its value or
 * its member list, and the Rename and Remove controls. */
function namedSetEntryMarkup(section, key, value, scalar, pendingRemoval) {
  const confirming = pendingRemoval && pendingRemoval.section === section && pendingRemoval.key === key;
  const removeControl = confirming
    ? `<div class="setremove-confirm">` +
      `<p class="note">${esc(referencingSentence(pendingRemoval.rules))}</p>` +
      `<button type="button" class="btn" data-act="cancel-remove">Cancel</button>` +
      `<button type="button" class="btn" data-act="confirm-remove">Remove anyway</button>` +
      `</div>`
    : `<button type="button" class="btn" data-act="remove-set">Remove</button>`;
  const valueControl = scalar
    ? `<input type="text" class="field mono setentry-address" value="${esc(value)}" aria-label="Address of ${esc(key)}">` +
      `<button type="button" class="btn" data-act="save-value">Save</button>`
    : membersMarkup(key, value);
  return (
    `<div class="setentry" data-key="${esc(key)}">` +
    `<div class="setentry-head">` +
    `<input type="text" class="field mono setentry-key" value="${esc(key)}" aria-label="Name">` +
    `<button type="button" class="btn" data-act="rename-set">Rename</button>` +
    removeControl +
    `</div>` +
    `<div class="setentry-value">${valueControl}</div>` +
    `</div>`
  );
}

/** membersMarkup returns one chip per member of a group, a tag owner mapping, or an IP
 * set, each with its own remove control, and a field to add one more member. */
function membersMarkup(key, members) {
  const list = (members || [])
    .map(
      (member) =>
        `<span class="chip mono">${esc(member)}` +
        `<button type="button" class="setmember-remove" data-act="remove-member" data-member="${esc(member)}" aria-label="Remove ${esc(member)} from ${esc(key)}">&times;</button>` +
        `</span>`,
    )
    .join("");
  return (
    `<div class="setmembers">${list}` +
    `<input type="text" class="field mono" data-add-member placeholder="Add a member" aria-label="Add a member of ${esc(key)}">` +
    `<button type="button" class="btn" data-act="add-member">Add member</button>` +
    `</div>`
  );
}

// ---------------------------------------------------------------------------
// SSH access (#321)
// ---------------------------------------------------------------------------

/** CHECK_PERIOD_PATTERN matches the duration grammar that Go's time.ParseDuration and
 *  the control server both accept: one or more signed number-unit pairs, in the manner
 *  of "20h" or "1h30m". Confirmed against the control server's ACL syntax reference,
 *  per docs/specs/features/13-visual-policy-advanced.md's Interfaces section. */
const CHECK_PERIOD_PATTERN = /^[+-]?(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+$/;

/**
 * parseSSHCheckPeriod validates the check period of an ssh entry, per FR-vadv-4. An
 * empty value is valid, because an accept action carries no check period. A value that
 * does not match the control server's duration grammar returns an error that names the
 * expected form, and it stages nothing.
 */
export function parseSSHCheckPeriod(text) {
  const value = (text || "").trim();
  if (value === "") {
    return { value: "", error: "" };
  }
  if (!CHECK_PERIOD_PATTERN.test(value)) {
    return { value: "", error: "The check period must be a duration, in the form 20h." };
  }
  return { value, error: "" };
}

/** sshRowFields returns the comma-joined text of one ssh entry's list fields, so the
 *  row markup and the add form build from one shape. */
function sshRowFields(entry) {
  return {
    src: (entry.src || []).join(", "),
    dst: (entry.dst || []).join(", "),
    users: (entry.users || []).join(", "),
    action: entry.action || "accept",
    checkPeriod: entry.checkPeriod || "",
  };
}

/** sshEntryWithField returns entry with field replaced by value. Setting action away
 *  from "check" drops checkPeriod, because an accept action carries no check period. */
export function sshEntryWithField(entry, field, value) {
  const next = { ...entry, [field]: value };
  if ((field === "action" && value !== "check") || (field === "checkPeriod" && value === "")) {
    delete next.checkPeriod;
  }
  return next;
}

/**
 * sshEntryMarkup returns one row of the SSH access section: its source, its
 * destination, its user list, and its action, per FR-vadv-3. A check action also shows
 * the check period, per FR-vadv-4.
 */
function sshEntryMarkup(entry, index) {
  const fields = sshRowFields(entry);
  const checkPeriod = fields.action === "check"
    ? `<input type="text" class="field mono" data-act="ssh-checkperiod" value="${esc(fields.checkPeriod)}" placeholder="20h" aria-label="Check period">`
    : "";
  return (
    `<div class="setentry" data-index="${index}">` +
    `<div class="setentry-head">` +
    `<input type="text" class="field mono" data-act="ssh-src" value="${esc(fields.src)}" aria-label="Source">` +
    `<input type="text" class="field mono" data-act="ssh-dst" value="${esc(fields.dst)}" aria-label="Destination">` +
    `<button type="button" class="btn" data-act="ssh-delete">Remove</button>` +
    `</div>` +
    `<div class="setentry-value">` +
    `<input type="text" class="field mono" data-act="ssh-users" value="${esc(fields.users)}" aria-label="Users">` +
    `<select class="field mono" data-act="ssh-action" aria-label="Action">` +
    `<option value="accept"${fields.action === "accept" ? " selected" : ""}>accept</option>` +
    `<option value="check"${fields.action === "check" ? " selected" : ""}>check</option>` +
    `</select>` +
    checkPeriod +
    limitsMarkup(ruleLimits(entry)) +
    `</div>` +
    `<p class="note ns-error"></p>` +
    `</div>`
  );
}

/**
 * sshSectionMarkup returns the SSH access section: one row per ssh entry, per
 * FR-vadv-3 to FR-vadv-5.
 */
function sshSectionMarkup(sections) {
  const entries = (sections && sections.ssh) || [];
  const rows = entries.map((entry, index) => sshEntryMarkup(entry, index)).join("");
  const empty = entries.length === 0 ? `<p class="note">This section holds no entry.</p>` : "";
  const addFields =
    `<input type="text" class="field mono" data-add-src placeholder="source" aria-label="New rule source">` +
    `<input type="text" class="field mono" data-add-dst placeholder="destination" aria-label="New rule destination">` +
    `<input type="text" class="field mono" data-add-users placeholder="users" aria-label="New rule users">` +
    `<select class="field mono" data-add-action aria-label="New rule action">` +
    `<option value="accept">accept</option><option value="check">check</option>` +
    `</select>`;
  return (
    `<div class="setlist" data-section="ssh">${rows}${empty}` +
    `<div class="setadd">${addFields}<button type="button" class="btn" data-act="add-ssh">Add</button></div>` +
    `</div>`
  );
}

// ---------------------------------------------------------------------------
// Auto-approvers (#322)
// ---------------------------------------------------------------------------

/** AUTO_APPROVER_EXIT_NODE_KEY names the exit node row's approver list to
 *  membersMarkup, so the row shares markup and wiring with a route's approver list.
 *  The exit node holds no CIDR key, per FR-vadv-6. */
const AUTO_APPROVER_EXIT_NODE_KEY = "the exit node";

/** autoApproverRouteMarkup returns one row of the auto-approvers section for one route,
 *  per FR-vadv-6: the route's CIDR and its approver list. */
function autoApproverRouteMarkup(cidr, approvers) {
  return (
    `<div class="setentry" data-cidr="${esc(cidr)}">` +
    `<div class="setentry-head">` +
    `<span class="field mono setentry-key">${esc(cidr)}</span>` +
    `<button type="button" class="btn" data-act="remove-route">Remove</button>` +
    `</div>` +
    `<div class="setentry-value">${membersMarkup(cidr, approvers)}</div>` +
    `</div>`
  );
}

/** autoApproverServiceMarkup returns one row of the auto-approvers section for one
 *  service, per FR-vadv-21. The row takes no edit, because Text changes a service. */
function autoApproverServiceMarkup(name, approvers) {
  return (
    `<div class="setentry">` +
    `<div class="setentry-head"><span class="name mono">${esc(name)}</span></div>` +
    `<div class="setentry-value"><span class="mono">${esc((approvers || []).join(", "))}</span></div>` +
    `</div>`
  );
}

/** autoApproverExitNodeMarkup returns the exit node row of the auto-approvers section,
 *  per FR-vadv-6: the exit node's approver list. */
function autoApproverExitNodeMarkup(approvers) {
  return (
    `<div class="setentry" data-exit-node>` +
    `<div class="setentry-head"><span class="field mono setentry-key">exit node</span></div>` +
    `<div class="setentry-value">${membersMarkup(AUTO_APPROVER_EXIT_NODE_KEY, approvers)}</div>` +
    `</div>`
  );
}

/**
 * autoApproversSectionMarkup returns the auto-approvers section: one row per route
 * CIDR and one row for the exit node, per FR-vadv-6. The operator adds a route CIDR
 * with an empty approver list, then adds an approver to it through the row, per
 * FR-vadv-7.
 *
 * The empty state reads the count of autoApproversCount, so the sentence and the count
 * of the section nav agree. The exit node row is a control, not an entry: it stays on
 * view when the section holds no entry, the same as the add control of a sibling
 * section.
 */
function autoApproversSectionMarkup(sections) {
  const autoApprovers = (sections && sections.autoApprovers) || {};
  const routes = autoApprovers.routes || {};
  const exitNode = autoApprovers.exitNode || [];
  const routeRows = Object.entries(routes)
    .map(([cidr, approvers]) => autoApproverRouteMarkup(cidr, approvers))
    .join("");
  const services = Object.entries(autoApprovers.services || {});
  const serviceRows = services.length === 0
    ? ""
    : services.map(([name, approvers]) => autoApproverServiceMarkup(name, approvers)).join("") +
      `<p class="note">Use Text to change the approvers of a service.</p>`;
  const empty =
    autoApproversCount(autoApprovers) === 0 ? `<p class="note">This section holds no entry.</p>` : "";
  const addFields = `<input type="text" class="field mono" data-add-cidr placeholder="CIDR" aria-label="New route CIDR">`;
  return (
    `<div class="setlist" data-section="autoApprovers">${routeRows}${autoApproverExitNodeMarkup(exitNode)}${empty}` +
    `<div class="setadd">${addFields}<button type="button" class="btn" data-act="add-route">Add a route</button></div>` +
    serviceRows +
    `</div>`
  );
}

// ---------------------------------------------------------------------------
// Node attributes (#323)
// ---------------------------------------------------------------------------

/** nodeAttrsRowFields returns the comma-joined text of one nodeAttrs entry's target and
 *  attribute lists, so the row markup and the add form build from one shape. A target of
 *  "*" joins as the literal character, per FR-vadv-8's edge case. */
function nodeAttrsRowFields(entry) {
  return {
    target: (entry.target || []).join(", "),
    attr: (entry.attr || []).join(", "),
  };
}

/** nodeAttrsEntryWithField returns entry with field replaced by value. */
export function nodeAttrsEntryWithField(entry, field, value) {
  return { ...entry, [field]: value };
}

/**
 * nodeAttrsEntryMarkup returns one row of the node attributes section: its target list
 * and its attribute list, per FR-vadv-8.
 */
function nodeAttrsEntryMarkup(entry, index) {
  const fields = nodeAttrsRowFields(entry);
  return (
    `<div class="setentry" data-index="${index}">` +
    `<div class="setentry-head">` +
    `<input type="text" class="field mono" data-act="nodeattrs-target" value="${esc(fields.target)}" aria-label="Target">` +
    `<button type="button" class="btn" data-act="nodeattrs-delete">Remove</button>` +
    `</div>` +
    `<div class="setentry-value">` +
    `<input type="text" class="field mono" data-act="nodeattrs-attr" value="${esc(fields.attr)}" aria-label="Attribute">` +
    `</div>` +
    `</div>`
  );
}

/**
 * nodeAttrsSectionMarkup returns the node attributes section: one row per nodeAttrs
 * entry, per FR-vadv-8 and FR-vadv-9.
 */
function nodeAttrsSectionMarkup(sections) {
  const entries = (sections && sections.nodeAttrs) || [];
  const rows = entries.map((entry, index) => nodeAttrsEntryMarkup(entry, index)).join("");
  const empty = entries.length === 0 ? `<p class="note">This section holds no entry.</p>` : "";
  const addFields =
    `<input type="text" class="field mono" data-add-target placeholder="target" aria-label="New entry target">` +
    `<input type="text" class="field mono" data-add-attr placeholder="attribute" aria-label="New entry attribute">`;
  return (
    `<div class="setlist" data-section="nodeAttrs">${rows}${empty}` +
    `<div class="setadd">${addFields}<button type="button" class="btn" data-act="add-nodeattrs">Add</button></div>` +
    `</div>`
  );
}

/**
 * bindNodeAttrsList wires the add, edit, and remove controls of the node attributes
 * section, per FR-vadv-9. Editing the target or the attribute list replaces the whole
 * field on change, in the manner of bindSSHList's source field.
 */
function bindNodeAttrsList(holder, id, sections) {
  const list = holder.querySelector('.setlist[data-section="nodeAttrs"]');
  if (!list) {
    return;
  }
  const entries = (sections && sections.nodeAttrs) || [];

  const targetField = list.querySelector("[data-add-target]");
  const attrField = list.querySelector("[data-add-attr]");
  const addButton = list.querySelector('.setadd [data-act="add-nodeattrs"]');
  if (addButton) {
    addButton.addEventListener("click", () => {
      const target = membersFromInput(targetField.value);
      const attr = membersFromInput(attrField.value);
      if (target.length === 0 || attr.length === 0) {
        return;
      }
      runAction(state.stageListAdd(id, "nodeAttrs", { target, attr }));
    });
  }

  for (const row of list.querySelectorAll(".setentry")) {
    const index = Number(row.getAttribute("data-index"));
    const entry = entries[index];
    const replace = (field, value) =>
      runAction(state.stageRuleReplace(id, "nodeAttrs", index, nodeAttrsEntryWithField(entry, field, value)));

    const del = row.querySelector('[data-act="nodeattrs-delete"]');
    if (del) {
      del.addEventListener("click", () => runAction(state.stageRuleRemove(id, "nodeAttrs", index)));
    }

    const rowTarget = row.querySelector('[data-act="nodeattrs-target"]');
    if (rowTarget) {
      rowTarget.addEventListener("change", () => replace("target", membersFromInput(rowTarget.value)));
    }
    const rowAttr = row.querySelector('[data-act="nodeattrs-attr"]');
    if (rowAttr) {
      rowAttr.addEventListener("change", () => replace("attr", membersFromInput(rowAttr.value)));
    }
  }
}

// ---------------------------------------------------------------------------
// Postures (#324)
// ---------------------------------------------------------------------------

/** postureExpression joins a posture's clause list into the single expression string
 *  the mockup shows, per FR-vadv-10. */
function postureExpression(clauses) {
  return (clauses || []).join(" && ");
}

/** postureClauses splits an expression string back into its clause list on the "&&"
 *  separator that postureExpression joins with, dropping every empty clause. */
function postureClauses(text) {
  return text
    .split("&&")
    .map((clause) => clause.trim())
    .filter((clause) => clause !== "");
}

/** postureAssertions returns the clause list of one postures entry, and null for a form
 *  that this section does not know. An entry is a list of clauses, or an object that
 *  holds the list in the field assertions, per FR-vadv-20. */
function postureAssertions(value) {
  const clauses = Array.isArray(value) ? value : value && value.assertions;
  return Array.isArray(clauses) ? clauses : null;
}

/** postureWithClauses returns the postures entry value with the clause list clauses. It
 *  keeps the form of the entry and each other field, per FR-vadv-20. */
export function postureWithClauses(value, clauses) {
  return Array.isArray(value) ? clauses : { ...value, assertions: clauses };
}

/**
 * postureEntryMarkup returns one row of the Postures section: its name and its
 * expression, per FR-vadv-10. readOnly drops the name field and the rename and remove
 * controls, per FR-vadv-11: the entry stays visible, but this screen does not change it.
 */
function postureEntryMarkup(name, clauses, readOnly) {
  const expression = esc(postureExpression(clauses));
  if (readOnly) {
    return (
      `<div class="setentry" data-key="${esc(name)}">` +
      `<div class="setentry-head"><span class="name mono">${esc(name)}</span></div>` +
      `<div class="setentry-value"><span class="expr mono">${expression}</span></div>` +
      `</div>`
    );
  }
  return (
    `<div class="setentry" data-key="${esc(name)}">` +
    `<div class="setentry-head">` +
    `<input type="text" class="field mono setentry-key" value="${esc(name)}" aria-label="Name">` +
    `<button type="button" class="btn" data-act="rename-posture">Rename</button>` +
    `<button type="button" class="btn" data-act="remove-posture">Remove</button>` +
    `</div>` +
    `<div class="setentry-value">` +
    `<input type="text" class="field mono" data-act="posture-expr" value="${expression}" aria-label="Expression of ${esc(name)}">` +
    `<button type="button" class="btn" data-act="save-posture">Save</button>` +
    `</div>` +
    `</div>`
  );
}

/**
 * posturesSectionMarkup returns the Postures section: one row per postures entry, per
 * FR-vadv-10. On a Headscale control server, HEADSCALE_UNSUPPORTED_SECTIONS marks the
 * entries read-only and states the reason, per FR-vadv-11; unlike an unsupported
 * named-set section, every entry stays visible.
 */
function posturesSectionMarkup(sections, kind) {
  const entries = namedSetEntries(sections, "postures");
  const readOnly = kind === "headscale" && HEADSCALE_UNSUPPORTED_SECTIONS.has("postures");
  const rows = entries
    .map(([name, value]) => {
      const clauses = postureAssertions(value);
      return postureEntryMarkup(name, clauses || [JSON.stringify(value)], readOnly || clauses === null);
    })
    .join("");
  const empty = entries.length === 0 ? `<p class="note">This section holds no entry.</p>` : "";
  const reason = readOnly ? unsupportedSectionMarkup("Postures") : "";
  const addRegion = readOnly
    ? ""
    : `<div class="setadd">` +
      `<input type="text" class="field mono" data-add-key placeholder="name" aria-label="New posture name">` +
      `<input type="text" class="field mono" data-add-value placeholder="expression" aria-label="New posture expression">` +
      `<button type="button" class="btn" data-act="add-posture">Add</button>` +
      `</div>`;
  return `<div class="setlist" data-section="postures">${reason}${rows}${empty}${addRegion}</div>`;
}

/**
 * bindPosturesList wires the add, rename, remove, and expression controls of the
 * Postures section, per FR-vadv-10. A read-only render carries none of these controls,
 * per FR-vadv-11, so it wires nothing.
 */
function bindPosturesList(holder, id, sections) {
  const list = holder.querySelector('.setlist[data-section="postures"]');
  if (!list) {
    return;
  }

  const nameField = list.querySelector("[data-add-key]");
  const exprField = list.querySelector("[data-add-value]");
  const addButton = list.querySelector('[data-act="add-posture"]');
  if (addButton) {
    addButton.addEventListener("click", () => {
      const name = nameField.value.trim();
      const expression = exprField.value.trim();
      if (!name || expression === "") {
        return;
      }
      runAction(state.addSetEntry(id, "postures", name, postureClauses(expression)));
    });
  }

  for (const entry of list.querySelectorAll(".setentry")) {
    const name = entry.getAttribute("data-key");

    const keyField = entry.querySelector(".setentry-key");
    const renameButton = entry.querySelector('[data-act="rename-posture"]');
    if (renameButton && keyField) {
      renameButton.addEventListener("click", () => {
        const newName = keyField.value.trim();
        if (!newName || newName === name) {
          return;
        }
        runAction(state.renameSetEntry(id, "postures", name, newName));
      });
    }

    const removeButton = entry.querySelector('[data-act="remove-posture"]');
    if (removeButton) {
      removeButton.addEventListener("click", () => runAction(state.removeSetEntry(id, "postures", name)));
    }

    const exprInput = entry.querySelector('[data-act="posture-expr"]');
    const saveButton = entry.querySelector('[data-act="save-posture"]');
    if (saveButton && exprInput) {
      saveButton.addEventListener("click", () => {
        const value = sections.postures[name];
        runAction(state.replaceSetValue(id, "postures", name, postureWithClauses(value, postureClauses(exprInput.value))));
      });
    }
  }
}

// ---------------------------------------------------------------------------
// Tests (#325, FR-vadv-12 to FR-vadv-17)
// ---------------------------------------------------------------------------

/** RUNNING_TESTS_LABEL is the label of the Run action while the control server checks
 *  the staged document's tests, per FR-vadv-13. */
export const RUNNING_TESTS_LABEL = "The control server checks the tests";

/** testAssertionRows returns one row per tests entry and one row per sshTests entry of
 *  sections, per FR-vadv-12. Each row carries the section and the index that a Remove
 *  click, and a match against a validate answer, needs. */
function testAssertionRows(sections) {
  const testsEntries = (sections && sections.tests) || [];
  const sshEntries = (sections && sections.sshTests) || [];
  return [
    ...testsEntries.map((entry, index) => ({ section: "tests", index, entry })),
    ...sshEntries.map((entry, index) => ({ section: "sshTests", index, entry })),
  ];
}

/** testExpectedSummary returns the expected-result text of one tests or one sshTests
 *  entry, joining its accept, check, and deny lists, per FR-vadv-12. A tests entry
 *  carries accept and deny alone; an sshTests entry also carries check, per the
 *  Interfaces section of docs/specs/features/13-visual-policy-advanced.md. */
function testExpectedSummary(entry) {
  const parts = [];
  if (entry.accept && entry.accept.length) {
    parts.push(`accept ${entry.accept.join(", ")}`);
  }
  if (entry.check && entry.check.length) {
    parts.push(`check ${entry.check.join(", ")}`);
  }
  if (entry.deny && entry.deny.length) {
    parts.push(`deny ${entry.deny.join(", ")}`);
  }
  return parts.join("; ");
}

/**
 * testAssertionResults reads the assertion results that a validate answer carries, per
 * FR-vadv-13.
 *
 * answer is {passed, result}, the value of POST /api/policy/{id}/validate. On a
 * failure, the Tailscale control server's validate route answers with
 * {"message": "...", "data": [{"user": "<src>", "errors": ["..."]}]}, confirmed against
 * the OpenAPI schema of operationId validateAndTestPolicyFile, retrieved 2026-08-23.
 * testAssertionResults keys its map on "user", which the row's src field matches.
 *
 * The result carries no such shape when a syntax error rejects the whole document, or
 * when the control server is Headscale, whose check route answers with a plain message
 * and no per-assertion detail. testAssertionResults then returns noData true, and the
 * caller shows the message in place of the rows, per the edge case of FR-vadv-12.
 */
function testAssertionResults(answer) {
  if (!answer) {
    return { ran: false, bySource: new Map() };
  }
  if (answer.passed) {
    return { ran: true, bySource: new Map() };
  }
  const trimmed = (answer.result || "").trim();
  if (trimmed !== "") {
    try {
      const parsed = JSON.parse(trimmed);
      if (Array.isArray(parsed.data)) {
        const bySource = new Map();
        for (const item of parsed.data) {
          if (item && item.user && Array.isArray(item.errors) && item.errors.length > 0) {
            bySource.set(item.user, item.errors.join("; "));
          }
        }
        return { ran: true, bySource };
      }
    } catch {
      // Falls through to noData: the result is not the structured shape this section
      // reads, so the section shows it verbatim instead of guessing a row.
    }
  }
  return { ran: true, noData: true, message: answer.result || "The control server reported no assertion result." };
}

/** testRowMarkup returns one row of the Tests section: its source, its expected result,
 *  and, once the operator ran the tests, its actual result as a state dot and a word,
 *  per FR-vadv-12 and .claude/rules/console-brand.md's rule for a state. */
function testRowMarkup(row, results) {
  const src = (row.entry && row.entry.src) || "";
  let actual = "";
  if (results.ran) {
    const failure = results.bySource.get(src);
    actual = failure
      ? `<span class="dot crit"></span><span class="mono">${esc(failure)}</span>`
      : `<span class="dot ok"></span><span>pass</span>`;
  }
  return (
    `<div class="setentry" data-section="${esc(row.section)}" data-index="${row.index}">` +
    `<div class="setentry-head">` +
    `<span class="name mono">${esc(src)}</span>` +
    `<button type="button" class="btn" data-act="test-delete">Remove</button>` +
    `</div>` +
    `<div class="setentry-value"><span class="mono">${esc(testExpectedSummary(row.entry))}</span>${actual}</div>` +
    `</div>`
  );
}

/**
 * testsSectionMarkup returns the Tests section: one row per tests and sshTests entry,
 * per FR-vadv-12, a Run action that FR-vadv-13 sends to the validate route, and an Add
 * action for a new tests entry.
 *
 * testsRun is {pending, answer}, or null before the operator ran the tests. When the
 * answer carries no assertion result, this section shows that message in place of the
 * rows, per FR-vadv-12's edge case, rather than guess which row failed.
 */
function testsSectionMarkup(sections, testsRun) {
  const run = testsRun || { pending: false, answer: null };
  const results = testAssertionResults(run.answer);
  const runLabel = run.pending ? RUNNING_TESTS_LABEL : "Run";
  const runButton = `<button type="button" class="btn sm" data-act="run-tests"${run.pending ? " disabled" : ""}>${esc(runLabel)}</button>`;

  if (results.noData) {
    return (
      `<div class="setlist" data-section="tests">${runButton}` +
      `<div class="unsup"><span class="dot crit"></span><p class="note">${esc(results.message)}</p></div>` +
      `</div>`
    );
  }

  const rows = testAssertionRows(sections);
  const rowsMarkup = rows.map((row) => testRowMarkup(row, results)).join("");
  const empty = rows.length === 0 ? `<p class="note">This section holds no entry.</p>` : "";
  const addFields =
    `<input type="text" class="field mono" data-add-src placeholder="source" aria-label="New test source">` +
    `<select class="field mono" data-add-action aria-label="New test expected result">` +
    `<option value="accept">accept</option><option value="deny">deny</option>` +
    `</select>` +
    `<input type="text" class="field mono" data-add-dst placeholder="destination" aria-label="New test destination">`;
  return (
    `<div class="setlist" data-section="tests">${runButton}${rowsMarkup}${empty}` +
    `<div class="setadd">${addFields}<button type="button" class="btn" data-act="add-test">Add</button></div>` +
    `</div>`
  );
}

/**
 * bindTestsList wires the Run, Add, and Remove controls of the Tests section, per
 * FR-vadv-13 and the staging flow of FR-vadv-12.
 */
function bindTestsList(holder, id) {
  const list = holder.querySelector('.setlist[data-section="tests"]');
  if (!list) {
    return;
  }

  const runButton = list.querySelector('[data-act="run-tests"]');
  if (runButton) {
    runButton.addEventListener("click", () => runAction(state.runTests(id)));
  }

  const srcField = list.querySelector("[data-add-src]");
  const actionField = list.querySelector("[data-add-action]");
  const dstField = list.querySelector("[data-add-dst]");
  const addButton = list.querySelector('[data-act="add-test"]');
  if (addButton && srcField && actionField && dstField) {
    addButton.addEventListener("click", () => {
      const src = srcField.value.trim();
      const dst = membersFromInput(dstField.value);
      if (!src || dst.length === 0) {
        return;
      }
      const entry = actionField.value === "deny" ? { src, deny: dst } : { src, accept: dst };
      runAction(state.stageListAdd(id, "tests", entry));
    });
  }

  for (const row of list.querySelectorAll(".setentry")) {
    const section = row.getAttribute("data-section");
    const index = Number(row.getAttribute("data-index"));
    const del = row.querySelector('[data-act="test-delete"]');
    if (del) {
      del.addEventListener("click", () => runAction(state.stageRuleRemove(id, section, index)));
    }
  }
}

/**
 * destHost returns the destination of one acls entry with its port removed.
 *
 * dst is one entry of an acls entry's dst field, in the form tag:server:* or
 * tag:server:443. The port comes after the last colon. A grants entry carries no port
 * in its dst field, because the Tailscale grants syntax holds the port in the ip field
 * instead, so destHost applies to an acls entry alone.
 */
function destHost(dst) {
  const at = dst.lastIndexOf(":");
  return at === -1 ? dst : dst.slice(0, at);
}

/** ruleLimits returns one text per limit that an acls, a grants, or an ssh entry puts on
 *  its paths: the device postures of the source, and the routers of the path. See
 *  FR-vacl-23. */
function ruleLimits(entry) {
  const names = (field) => (entry && Array.isArray(entry[field]) ? entry[field] : []);
  const limits = [];
  if (names("srcPosture").length > 0) {
    limits.push(`requires ${names("srcPosture").join(", ")}`);
  }
  if (names("via").length > 0) {
    limits.push(`via ${names("via").join(", ")}`);
  }
  return limits;
}

/** limitsMarkup returns one chip per limit of an entry. */
function limitsMarkup(limits) {
  return limits.map((limit) => `<span class="chip mono">${esc(limit)}</span>`).join("");
}

/** aclPairs returns one {src, dst, limited} pair for every source and destination that one
 *  acls entry names, with the port removed from each destination. */
function aclPairs(rule) {
  const srcs = aclList(rule, "src");
  const dsts = aclList(rule, "dst").map(destHost);
  const limited = ruleLimits(rule).length > 0;
  const pairs = [];
  for (const src of srcs) {
    for (const dst of dsts) {
      pairs.push({ src, dst, limited });
    }
  }
  return pairs;
}

/** grantPairs returns one {src, dst, limited} pair for every source and destination that
 *  one grants entry names. A grants entry's dst field carries no port. */
function grantPairs(entry) {
  const srcs = (entry && entry.src) || [];
  const dsts = (entry && entry.dst) || [];
  const limited = ruleLimits(entry).length > 0;
  const pairs = [];
  for (const src of srcs) {
    for (const dst of dsts) {
      pairs.push({ src, dst, limited });
    }
  }
  return pairs;
}

/** reachabilityPairs returns one {src, dst, limited} pair for every path that an acls entry or a
 *  grants entry of sections allows. */
function reachabilityPairs(sections) {
  const acls = (sections && sections.acls) || [];
  const grants = (sections && sections.grants) || [];
  return [...acls.flatMap(aclPairs), ...grants.flatMap(grantPairs)];
}

/**
 * MATRIX_IDENTITY_SECTIONS lists the named-set section whose key names an identity that
 * the matrix places on an axis, per FR-vacl-7 and the operator's decision of 2026-08-24.
 *
 * A groups key, a tagOwners key, and a hosts key each name the identity in the exact form
 * that a rule's src field and dst field carry. The key alone therefore gives the axis
 * label. The ipsets section is absent, because a rule names an IP set as `ipset:<name>`.
 * This repository writes an ipsets key both with and without that prefix. A Headscale
 * control server also supports no ipsets section, per FR-vacl-19.
 */
const MATRIX_IDENTITY_SECTIONS = ["groups", "tagOwners", "hosts"];

/** namedIdentities returns every identity that a named-set section of sections defines. */
function namedIdentities(sections) {
  return MATRIX_IDENTITY_SECTIONS.flatMap((key) => Object.keys((sections && sections[key]) || {}));
}

/**
 * selfReference tells whether one square of the matrix names one identity on both axes.
 *
 * The wildcard * matches every identity, so a * row and a * column name the path from
 * everything to everything. That path is a rule that the operator holds and removes, and
 * not the self-reference that FR-editor-10 of features/07-console-access-editor.md calls
 * not applicable.
 */
function selfReference(from, to) {
  return from === to && from !== "*";
}

/**
 * allowsByDefault tells whether the control server allows every path because the document
 * holds no acls key and no grants key. An empty acls key denies every path instead, and
 * both forms parse into the same empty list, so section_keys alone separates them.
 *
 * Tailscale: the page docs/reference/examples/acls of tailscale.com states that a policy
 * file that omits the acls field is equivalent to the default allow all policy. Headscale:
 * compileFilterRules of hscontrol/policy/v2/filter.go at tag v0.29.9 returns
 * FilterAllowAll for that document.
 */
function allowsByDefault(sections) {
  const keys = sections && sections.section_keys;
  return Array.isArray(keys) && !keys.includes("acls") && !keys.includes("grants");
}

/**
 * ALLOW_ALL_ENTRY is the acls entry that states the default of the control server. The
 * first rule of a document ends the default, so the operator writes this entry first.
 */
export const ALLOW_ALL_ENTRY = { action: "accept", src: ["*"], dst: ["*:*"] };

/**
 * matrixSquare returns one square of the reachability matrix.
 *
 * allowed holds the key "source destination" of every allowed path, and it is null while
 * the control server allows every path by default. A square that names
 * one identity on both axes is inert, in the manner of FR-editor-10 of
 * features/07-console-access-editor.md, because a path from one node to itself names
 * nothing to allow or to deny.
 */
function matrixSquare(from, to, allowed) {
  const inert = selfReference(from, to);
  const on = !inert && (allowed === null || allowed.has(`${from} ${to}`));
  const limited = on && allowed !== null && allowed.get(`${from} ${to}`);
  let label = `${from} to ${to}, no rule`;
  if (inert) {
    label = `${from} to ${to}, not applicable`;
  } else if (allowed === null) {
    label = `${from} to ${to}, allowed by default`;
  } else if (limited) {
    label = `${from} to ${to}, allowed with a limit`;
  } else if (on) {
    label = `${from} to ${to}, allowed`;
  }
  return { from, to, allowed: on, limited, inert, label };
}

/**
 * matrixModel returns the grid of squares of the reachability matrix, per FR-vacl-7.
 *
 * sections is the answer of POST .../sections. The matrix places two kinds of identity on
 * both axes, and it sorts them so the grid draws the same order on every call. The first
 * kind is every tag, group, and autogroup that an acls entry or a grants entry
 * references. The second kind is every tag, group, and host alias that a named-set
 * section defines. The second kind answers issue #351. A rule is the only way to reach a
 * square, so an identity that no rule references yet needs a row. The row gives the
 * operator the square that grants the first path. matrixModel carries no port, because the
 * ports live in the rule list that features/12-visual-acl-editor.md's issue #317 builds.
 *
 * byDefault is true while the control server allows every path by default, per FR-vacl-20.
 */
export function matrixModel(sections) {
  const pairs = reachabilityPairs(sections);
  const nodeSet = new Set(namedIdentities(sections));
  for (const pair of pairs) {
    nodeSet.add(pair.src);
    nodeSet.add(pair.dst);
  }
  const nodes = [...nodeSet].sort();
  const byDefault = allowsByDefault(sections);
  // allowed maps each path to true when every entry that allows it carries a limit.
  const allowed = byDefault ? null : new Map();
  if (allowed) {
    for (const pair of pairs) {
      const key = `${pair.src} ${pair.dst}`;
      allowed.set(key, pair.limited && allowed.get(key) !== false);
    }
  }
  return {
    nodes,
    byDefault,
    rows: nodes.map((source) => ({
      source,
      squares: nodes.map((destination) => matrixSquare(source, destination, allowed)),
    })),
  };
}

/**
 * matrixClickPlan returns the edit that one click on a matrix square stages, and null
 * for a square that names one identity on both axes, per FR-vacl-7.
 *
 * An empty square plans one acls entry that allows every port from the row's source to
 * the column's destination, per FR-vacl-8. A filled square plans the removal of every
 * acls entry and every grants entry that names that path, per FR-vacl-9. Removing an
 * entry at index i shifts every later index of its own section down by one, so the plan
 * orders each section's removals from the highest index to the lowest.
 *
 * matrixClickPlan returns null while the control server allows every path by default,
 * because the first rule denies every path that it does not name. See FR-vacl-20.
 */
export function matrixClickPlan(sections, from, to) {
  if (selfReference(from, to) || allowsByDefault(sections)) {
    return null;
  }
  const acls = (sections && sections.acls) || [];
  const grants = (sections && sections.grants) || [];
  const matches = (entries, pairsOf) =>
    entries.reduce((indices, entry, index) => {
      if (pairsOf(entry).some((pair) => pair.src === from && pair.dst === to)) {
        indices.push(index);
      }
      return indices;
    }, []);
  const removals = [
    ...matches(acls, aclPairs)
      .sort((a, b) => b - a)
      .map((index) => ({ section: "acls", index })),
    ...matches(grants, grantPairs)
      .sort((a, b) => b - a)
      .map((index) => ({ section: "grants", index })),
  ];
  if (removals.length > 0) {
    return { op: "remove", removals };
  }
  return {
    op: "add",
    section: "acls",
    entry: { action: "accept", src: [from], dst: [`${to}:*`] },
  };
}

/**
 * matrixMarkup returns the reachability matrix region.
 *
 * model is the value that matrixModel returned. The square is a button, so it reaches
 * focus by keyboard, and an inert square carries the disabled attribute per FR-vacl-7. The
 * console binds the click, the hover, the focus, and the blur handlers after it sets
 * this markup, because a handler that a string carries never runs. The wrapper `.ac-mtx-wrap`
 * carries the horizontal scroll, so a wide matrix stays inside its own card.
 *
 * While the control server allows every path by default, no square takes a click, and the
 * region offers the action that writes the default as a rule, per FR-vacl-20.
 */
export function matrixMarkup(model) {
  const columns = model.nodes.map((node) => `<th class="col" scope="col">${esc(node)}</th>`).join("");
  const rows = model.rows
    .map((row) => {
      const cells = row.squares
        .map((square) => {
          const state = square.inert ? " inert" : square.limited ? " on limited" : square.allowed ? " on" : "";
          const className = `ac-square${state}`;
          const fixed = square.inert || model.byDefault;
          const disabled = fixed ? " disabled" : "";
          const data = fixed ? "" : ` data-from="${esc(square.from)}" data-to="${esc(square.to)}"`;
          return `<td><button type="button" class="${className}" aria-label="${esc(square.label)}"${disabled}${data}></button></td>`;
        })
        .join("");
      return `<tr><th class="row" scope="row">${esc(row.source)}</th>${cells}</tr>`;
    })
    .join("");
  return (
    `<div class="card ac-matrix">` +
    `<span class="label">Reachability</span>` +
    (model.byDefault
      ? `<p class="note">This document holds no acls section and no grants section, so the control server allows every path. ` +
        `The first rule ends that default, and the control server then denies each path that no rule names.</p>` +
        `<button type="button" class="btn" data-act="write-allow-all">Write the default as a rule</button>`
      : `<p class="note">A filled square means that an acls entry or a grants entry allows the path. The ports live in the rule list.` +
        (model.rows.some((row) => row.squares.some((square) => square.limited))
          ? ` A square with an outline means that a posture or a route limits the path, and the rule list names it.`
          : "") +
        `</p>`) +
    `<div class="ac-mtx-wrap"><table class="ac-mtx"><thead><tr><th></th>${columns}</tr></thead><tbody>${rows}</tbody></table></div>` +
    `</div>`
  );
}

// ---------------------------------------------------------------------------
// The rule list. FR-vacl-10 to FR-vacl-12.
// ---------------------------------------------------------------------------

/** ruleAllPorts is the label a row states when its entry names no port. */
const RULE_ALL_PORTS = "all ports";

/**
 * rulePortPattern matches one port entry: a protocol, one port, and an optional second
 * port. It repeats internal/access/rules.go's pattern word for word, per FR-vacl-12.
 */
const rulePortPattern = /^(tcp|udp)\/([0-9]{1,5})(?:-([0-9]{1,5}))?$/;

/**
 * rulePortFailure returns the message of a bad port entry, and null for a good entry.
 *
 * entry is one item of the port list of a row, in the form tcp/22 or udp/1-1024. The
 * three messages repeat internal/ui/static/access.js's portFailure word for word, which
 * itself repeats internal/access/rules.go, per FR-vacl-12 and issue #290.
 */
function rulePortFailure(entry) {
  const match = rulePortPattern.exec(entry);
  if (match === null) {
    return `invalid port ${JSON.stringify(entry)}: the form is tcp/<n>, udp/<n>, tcp/<n>-<m>, or udp/<n>-<m>, for example tcp/22`;
  }
  const range = `invalid port ${JSON.stringify(entry)}: a port number is between 1 and 65535`;
  const low = Number(match[2]);
  if (low < 1 || low > 65535) {
    return range;
  }
  if (match[3] !== undefined) {
    const high = Number(match[3]);
    if (high < 1 || high > 65535) {
      return range;
    }
    if (high < low) {
      return `invalid port ${JSON.stringify(entry)}: the second number is lower than the first`;
    }
  }
  return null;
}

/**
 * parseRulePorts returns the port list that one port field of the rule list holds.
 *
 * text is the text of the field. The comma separates the entries, and parseRulePorts
 * removes the space around each entry. An empty field returns an empty port list, which
 * allows every port. parseRulePorts returns {ports: null, error: "<message>"} for a bad
 * entry, so one bad entry rejects the whole field. FR-vacl-12.
 */
export function parseRulePorts(text) {
  const entries = String(text)
    .split(",")
    .map((entry) => entry.trim())
    .filter((entry) => entry !== "");
  for (const entry of entries) {
    const failure = rulePortFailure(entry);
    if (failure !== null) {
      return { ports: null, error: failure };
    }
  }
  return { ports: entries, error: null };
}

/**
 * destHostPort returns the destination of one acls entry's dst with its port split out.
 *
 * dst is one entry of an acls entry's dst field, in the form tag:server:* or
 * tag:server:443. The port comes after the last colon.
 */
function destHostPort(dst) {
  const at = dst.lastIndexOf(":");
  return at === -1 ? { host: dst, port: "*" } : { host: dst.slice(0, at), port: dst.slice(at + 1) };
}

/**
 * aclPortsOf returns the port list of one acls entry, in the tcp/<n> form, and an empty
 * list for an entry that allows every port. An acls entry carries one protocol for the
 * whole entry, in its proto field.
 */
function aclPortsOf(entry) {
  const proto = (entry && entry.proto) || "";
  const ports = new Set();
  for (const dst of aclList(entry, "dst")) {
    ports.add(destHostPort(dst).port);
  }
  if (ports.size === 0 || ports.has("*")) {
    return [];
  }
  return [...ports].sort().map((port) => (proto ? `${proto}/${port}` : port));
}

/**
 * grantPortsOf returns the port list of one grants entry, in the tcp/<n> form, and an
 * empty list for an entry that allows every port. A grants entry's ip field carries the
 * protocol and the port together, separated by a colon, for example tcp:443; the rule
 * list states the same value with a slash, matching FR-vacl-12's format.
 *
 * An ip field that holds the wildcard names every port, so grantPortsOf returns an empty
 * list for it, in the manner of aclPortsOf. The row then states the words all ports, and
 * the raw wildcard reaches no field of the console.
 */
function grantPortsOf(entry) {
  if (grantIpAllowsEveryPort(entry)) {
    return [];
  }
  return ((entry && entry.ip) || []).map((one) => String(one).replace(":", "/"));
}

/** grantIpAllowsEveryPort reports whether one grants entry's ip field holds the wildcard. */
function grantIpAllowsEveryPort(entry) {
  return ((entry && entry.ip) || []).includes("*");
}

/**
 * grantCapabilityNames returns the name of every application capability that one grants
 * entry's app field carries, and an empty list for an entry that carries none. FR-vacl-11.
 */
function grantCapabilityNames(entry) {
  const app = entry && entry.app;
  return app && typeof app === "object" ? Object.keys(app) : [];
}

/**
 * removeGrantCapability returns a grants entry with the named capability removed. It
 * removes the whole app field once no capability remains, and it changes no parameter of
 * a capability it keeps, per FR-vacl-11's out-of-scope statement.
 */
export function removeGrantCapability(entry, name) {
  if (!entry || !entry.app || !(name in entry.app)) {
    return entry;
  }
  const app = { ...entry.app };
  delete app[name];
  const next = { ...entry, app };
  if (Object.keys(app).length === 0) {
    delete next.app;
  }
  return next;
}

/**
 * renameGrantCapability returns a grants entry with one capability's name changed. It
 * keeps the capability's own parameters unchanged, per FR-vacl-11's out-of-scope
 * statement.
 */
export function renameGrantCapability(entry, oldName, newName) {
  if (!entry || !entry.app || !(oldName in entry.app) || newName === "" || oldName === newName) {
    return entry;
  }
  const app = {};
  for (const [key, value] of Object.entries(entry.app)) {
    app[key === oldName ? newName : key] = value;
  }
  return { ...entry, app };
}

/**
 * ruleEntryWithPorts returns row's entry with its port list replaced by ports, in the
 * form parseRulePorts returned. FR-editor-19's equivalent for the rule list.
 *
 * An empty port list on a grants entry whose ip field is the wildcard keeps the wildcard.
 * The words all ports name both an absent ip field and the wildcard, and Tailscale states
 * no meaning for an absent ip field, so a rewrite of one form into the other changes the
 * document for no gain.
 *
 * An acls entry carries its ports inside its destinations. An entry that states no
 * destination therefore takes no port, and ruleEntryWithPorts returns it unchanged.
 */
export function ruleEntryWithPorts(row, ports) {
  if (row.section === "grants") {
    const next = { ...row.entry };
    if (ports.length === 0) {
      if (!grantIpAllowsEveryPort(row.entry)) {
        delete next.ip;
      }
    } else {
      next.ip = ports.map((port) => port.replace("/", ":"));
    }
    return next;
  }
  const field = aclField(row.entry, "dst");
  const hosts = [...new Set(aclList(row.entry, "dst").map((dst) => destHostPort(dst).host))];
  if (hosts.length === 0) {
    return row.entry;
  }
  if (ports.length === 0) {
    const next = { ...row.entry, [field]: hosts.map((host) => `${host}:*`) };
    delete next.proto;
    return next;
  }
  const protocols = new Set(ports.map((port) => port.split("/")[0]));
  const proto = protocols.size === 1 ? [...protocols][0] : "";
  const bare = ports.map((port) => port.split("/").slice(1).join("/"));
  const dst = hosts.flatMap((host) => bare.map((port) => `${host}:${port}`));
  const next = { ...row.entry, [field]: dst };
  if (proto) {
    next.proto = proto;
  } else {
    delete next.proto;
  }
  return next;
}

/** entryStaged reports whether entry has no match, by content, in baseList. */
function entryStaged(baseList, entry) {
  if (!baseList) {
    return false;
  }
  return !baseList.some((one) => JSON.stringify(one) === JSON.stringify(entry));
}

/**
 * aclRow returns one row of the rule list for one acls entry.
 *
 * index is the entry's position in the acls array, which /sections/edit takes for a
 * replace or a remove. baseList is the acls array of the document the console read, or
 * null when it holds none yet; entryStaged marks the row staged when entry carries no
 * match there.
 */
function aclRow(entry, index, baseList) {
  const hosts = [...new Set(aclList(entry, "dst").map((dst) => destHostPort(dst).host))];
  const ports = aclPortsOf(entry);
  return {
    section: "acls",
    index,
    from: aclList(entry, "src").join(", "),
    to: hosts.join(", "),
    ports,
    allPorts: ports.length === 0,
    portsText: ports.join(", "),
    chip: "acls",
    limits: ruleLimits(entry),
    caps: [],
    staged: entryStaged(baseList, entry),
    entry,
  };
}

/** grantRow returns one row of the rule list for one grants entry. See aclRow. */
function grantRow(entry, index, baseList) {
  const ports = grantPortsOf(entry);
  const caps = grantCapabilityNames(entry);
  return {
    section: "grants",
    index,
    from: (entry.src || []).join(", "),
    to: (entry.dst || []).join(", "),
    ports,
    allPorts: ports.length === 0,
    portsText: ports.join(", "),
    chip: caps.length > 0 ? `grants · app: ${caps.join(", ")}` : "grants",
    limits: ruleLimits(entry),
    caps,
    staged: entryStaged(baseList, entry),
    entry,
  };
}

/**
 * ruleRows returns one row per acls entry and per grants entry of sections, per
 * FR-vacl-10.
 *
 * baseSections is the sections of the document the console read, or null before the
 * console holds one; a row that carries no match there reads staged, in the manner of
 * access.js's ruleListModel. Two entries with the same source and the same destination
 * and different ports each get their own row, because ruleRows draws one row per entry
 * and never merges entries.
 */
export function ruleRows(sections, baseSections = null) {
  const acls = (sections && sections.acls) || [];
  const grants = (sections && sections.grants) || [];
  const baseAcls = baseSections ? baseSections.acls || [] : null;
  const baseGrants = baseSections ? baseSections.grants || [] : null;
  return [
    ...acls.map((entry, index) => aclRow(entry, index, baseAcls)),
    ...grants.map((entry, index) => grantRow(entry, index, baseGrants)),
  ];
}

/** capMarkup returns the application capability chips of one grants row. FR-vacl-11. */
function capMarkup(row) {
  if (row.caps.length === 0) {
    return "";
  }
  const items = row.caps
    .map((name) => {
      const label = `the app capability ${name} of ${row.from} to ${row.to}`;
      return (
        `<span class="ac-cap">` +
        `<input type="text" class="field ac-capfield mono" data-act="cap-rename" data-cap="${esc(name)}" value="${esc(name)}" aria-label="The name of ${esc(label)}">` +
        `<button type="button" class="btn ac-del" data-act="cap-delete" data-cap="${esc(name)}" aria-label="Remove ${esc(label)}">Delete</button>` +
        `</span>`
      );
    })
    .join("");
  return `<div class="ac-caps grant-caps">${items}</div>`;
}

/** ruleRowMarkup returns one row of the rule list. */
function ruleRowMarkup(row) {
  const ports = row.allPorts
    ? `<span class="ac-noports mono">${RULE_ALL_PORTS}</span>`
    : `<div class="ac-ports">${row.ports.map((port) => `<span class="chip mono">${esc(port)}</span>`).join("")}</div>`;
  const staged = row.staged ? `<span class="chip mono">staged</span>` : "";
  const label = `${row.from} to ${row.to}`;
  return (
    `<div class="ac-ruleline" data-section="${esc(row.section)}" data-index="${row.index}">` +
    `<div class="ac-rule">` +
    `<span class="ac-end mono">${esc(row.from)}</span>` +
    `<span class="ac-conn"></span>` +
    `<span class="ac-end mono">${esc(row.to)}</span>` +
    ports +
    `<input type="text" class="field ac-portfield mono" data-act="rule-ports" value="${esc(row.portsText)}" placeholder="${RULE_ALL_PORTS}" aria-label="The ports of ${esc(label)}">` +
    `<span class="chip mono">${esc(row.chip)}</span>` +
    limitsMarkup(row.limits) +
    staged +
    `<button type="button" class="btn ac-del" data-act="rule-delete" aria-label="Delete the rule ${esc(label)}">Delete</button>` +
    `</div>` +
    capMarkup(row) +
    `<p class="note ns-error"></p>` +
    `</div>`
  );
}

/**
 * ruleListMarkup returns the rule list region: one row per acls entry and per grants
 * entry, per FR-vacl-10. Denial is the absence of a row, so no row exists for a path no
 * entry allows. byDefault is true while the control server allows every path by default,
 * per FR-vacl-20.
 */
export function ruleListMarkup(rows, byDefault = false) {
  const note = `<p class="note">One row per acls entry and per grants entry. The port field takes a list that the comma separates, in the form tcp/22, udp/1-1024.</p>`;
  if (byDefault) {
    return `<div class="card ac-rules"><span class="label">Rules</span><p class="note">No rule exists, and the control server allows every path.</p></div>`;
  }
  if (rows.length === 0) {
    return `<div class="card ac-rules"><span class="label">Rules</span>${note}<p class="note">No acls entry and no grants entry exist. Click a square of the matrix to stage one.</p></div>`;
  }
  const lines = rows.map(ruleRowMarkup).join("");
  return `<div class="card ac-rules"><span class="label">Rules</span>${note}<div class="ac-rulelist">${lines}</div></div>`;
}

/**
 * bindRuleList wires the rule list to the state, per FR-vacl-10 to FR-vacl-12.
 *
 * Delete removes the row's entry. Changing the port field validates the entry against
 * parseRulePorts and states the message inline on a bad entry, without staging
 * anything, matching access.js's equivalent field. Deleting or renaming a capability
 * changes the row's app field alone, per FR-vacl-11.
 */
function bindRuleList(holder, id, rows) {
  const list = holder.querySelector(".ac-rulelist");
  if (!list) {
    return;
  }
  for (const line of list.querySelectorAll(".ac-ruleline")) {
    const section = line.getAttribute("data-section");
    const index = Number(line.getAttribute("data-index"));
    const row = rows.find((one) => one.section === section && one.index === index);
    const message = line.querySelector(".ns-error");

    const del = line.querySelector('[data-act="rule-delete"]');
    if (del) {
      del.addEventListener("click", () => runAction(state.stageRuleRemove(id, section, index)));
    }

    const field = line.querySelector('[data-act="rule-ports"]');
    if (field) {
      field.addEventListener("change", () => {
        const result = parseRulePorts(field.value);
        if (result.error) {
          if (message) {
            message.textContent = result.error;
          }
          field.setAttribute("aria-invalid", "true");
          return;
        }
        runAction(state.stageRuleReplace(id, section, index, ruleEntryWithPorts(row, result.ports)));
      });
    }

    for (const del2 of line.querySelectorAll('[data-act="cap-delete"]')) {
      const name = del2.getAttribute("data-cap");
      del2.addEventListener("click", () => runAction(state.stageRuleReplace(id, section, index, removeGrantCapability(row.entry, name))));
    }
    for (const capField of line.querySelectorAll('[data-act="cap-rename"]')) {
      const before = capField.getAttribute("data-cap");
      capField.addEventListener("change", () => {
        runAction(state.stageRuleReplace(id, section, index, renameGrantCapability(row.entry, before, capField.value)));
      });
    }
  }
}

/** The label of the validate action while the control server checks the document. */
export const VALIDATING_LABEL = "The control server checks the document";

/** The label of the push action while the control server takes the document. */
export const PUSHING_LABEL = "The control server takes the document";

/**
 * actionsModel returns the controls of the editor region, in the order that they draw.
 *
 * model is the value that editorModel returned. The push is enabled in the stage validated
 * and in no other stage, which FR-policy-25 states. The accent marks the push alone,
 * because the push is the affirmative action of this view.
 * A tailnet that takes no write gets every control disabled, and a request that runs
 * disables every control until the answer arrives.
 * Push also stays disabled while a Headscale document holds a postures key, per
 * FR-vadv-11. The control server does not support that key.
 * The trigger is the key, not the entry count. The answer field section_keys names every
 * key that the document holds. An empty postures key and an absent one parse into the
 * same empty map.
 */
export function actionsModel(model) {
  if (model.state !== "document") {
    return [];
  }
  const busy = model.stage === "validating" || model.stage === "pushing";
  const writable = !model.readOnly && !busy;
  const sectionKeys = (model.sections && model.sections.section_keys) || [];
  const holdsUnsupportedPosture =
    model.kind === "headscale" &&
    HEADSCALE_UNSUPPORTED_SECTIONS.has("postures") &&
    sectionKeys.includes("postures");
  return [
    {
      id: "validate",
      label: model.stage === "validating" ? VALIDATING_LABEL : "Validate",
      accent: false,
      disabled: !writable,
    },
    { id: "discard", label: "Discard", accent: false, disabled: !model.edited || busy },
    {
      id: "push",
      label: model.stage === "pushing" ? PUSHING_LABEL : "Push",
      accent: true,
      disabled: model.stage !== "validated" || holdsUnsupportedPosture,
    },
  ];
}

/**
 * resultModel returns what the result region states, and null while no action returned.
 *
 * model is the value that editorModel returned. Every message of the control server and of
 * the daemon reaches the field message or the field errors word for word, because
 * .claude/rules/ste.md states that a rewritten message is destroyed evidence.
 * The field reread is true for the conflict alone, which offers the re-read action.
 */
export function resultModel(model) {
  const result = (tone, word, sentence, extra = {}) => ({
    tone,
    word,
    sentence,
    errors: [],
    message: "",
    reread: false,
    ...extra,
  });

  switch (model.stage) {
    case "validated": {
      const detail = model.result && model.result !== "{}" ? { message: model.result } : {};
      if (model.warning) {
        // The control server accepts a write of a document that holds a warning, which the
        // OpenAPI schema of operationId validateAndTestPolicyFile states. Push therefore
        // stays available, and this sentence names a warning rather than a rejection.
        return result("warn", "warning", "The control server accepted the document, and it stated a warning. Push stays available.", detail);
      }
      return result("ok", "validated", "The control server accepted the document.", detail);
    }
    case "validate-failed":
      if (model.testsFailed) {
        // The control server refuses a write whose test fails, which the OpenAPI schema of
        // operationId setPolicyFile states. Push therefore stays disabled, and this
        // sentence names that reason rather than the reason of a malformed document.
        return result("crit", "test failed", "The control server accepts no document whose test fails. Push stays disabled while a test of this document fails.", {
          errors: validateErrors(model.result),
        });
      }
      return result("crit", "validate failed", "The control server rejected the document.", {
        errors: validateErrors(model.result),
      });
    case "validate-error":
      return result("crit", "validate failed", "The control server did not check the document.", {
        errors: validateErrors(model.result),
      });
    case "pushed":
      return result("ok", "pushed", "The control server accepted the document, and the daemon recorded the event policy.pushed.", {
        message: model.result,
      });
    case "conflict":
      return result("warn", "conflict", "Another person changed the policy document of the control server after this console read it. The control server kept its document, and this editor keeps your text.", {
        message: model.result,
        reread: true,
      });
    case "push-failed":
      return result("crit", "push failed", "The control server did not take the document.", { message: model.result });
    default:
      return null;
  }
}

/** gutterMarkup returns one element per line of the document. */
function gutterMarkup(lines) {
  let markup = "";
  for (let line = 1; line <= lines; line += 1) {
    markup += `<div>${line}</div>`;
  }
  return `<div class="pol-gut" aria-hidden="true">${markup}</div>`;
}

/** noteMarkup returns one sentence of the editor region. */
function noteMarkup(sentence) {
  return sentence ? `<p class="note">${esc(sentence)}</p>` : "";
}

/** detailMarkup returns the message of the daemon word for word, as a machine value. */
function detailMarkup(detail) {
  return detail ? `<p class="pol-detail mono">${esc(detail)}</p>` : "";
}

/** buttonMarkup returns one control of the editor region. */
function buttonMarkup(control) {
  const className = control.accent && !control.disabled ? "btn primary" : "btn";
  return (
    `<button type="button" class="${className}" data-act="${esc(control.id)}"${control.disabled ? " disabled" : ""}>` +
    `${esc(control.label)}</button>`
  );
}

/**
 * actionsMarkup returns the controls of the editor region.
 *
 * controls is the list that actionsModel returned. The two sentences of PUSH_STATEMENT
 * come before the controls, because .claude/rules/ste.md states that a warning comes
 * before the step that it applies to.
 */
export function actionsMarkup(controls) {
  if (controls.length === 0) {
    return `<div class="pol-acts"></div>`;
  }
  return (
    `<div class="pol-acts">` +
    `<div class="pol-push-note">` +
    `<p class="note">${esc(PUSH_STATEMENT.effect)}</p>` +
    `<p class="note">${esc(PUSH_STATEMENT.survives)}</p>` +
    `</div>` +
    `<div class="pol-btns">${controls.map(buttonMarkup).join("")}</div>` +
    `</div>`
  );
}

/**
 * resultMarkup returns the result region of the last action.
 *
 * result is the value that resultModel returned, or null. The state reads as a coloured
 * dot and a lowercase word. Every message of the control server draws in the mono
 * typeface, because the control server owns that text.
 */
export function resultMarkup(result) {
  if (!result) {
    return `<div class="pol-result"></div>`;
  }
  const errors = result.errors
    .map((one) => {
      const line = one.line === null ? "" : `<span class="pol-err-line mono">line ${one.line}</span>`;
      return `<div class="pol-err">${line}<span class="pol-err-msg mono">${esc(one.message)}</span></div>`;
    })
    .join("");
  const message = result.message ? `<p class="pol-detail mono">${esc(result.message)}</p>` : "";
  const reread = result.reread
    ? `<div class="pol-btns">${buttonMarkup({ id: "reread", label: "Read the document again", accent: false, disabled: false })}</div>`
    : "";
  return (
    `<div class="pol-result">` +
    `<div class="pol-res-head"><span class="dot ${esc(result.tone)}"></span><span class="pol-word">${esc(result.word)}</span></div>` +
    `<p class="note">${esc(result.sentence)}</p>` +
    message +
    (errors ? `<div class="pol-errs">${errors}</div>` : "") +
    reread +
    `</div>`
  );
}

/**
 * editorMarkup returns the editor region of one model.
 *
 * The statement of FR-policy-28 comes first in every state, therefore the operator reads
 * it before the document. The serializer escapes every value that the daemon reported: a
 * policy document is text of a control server and the console has no authentication.
 *
 * toggle is the value that toggleModel returned, and it is null before a tailnet holds a
 * document. It draws the Visual/Text control of FR-vacl-1, and it selects the visual
 * editor region or the text editor region below it, per FR-vacl-2 and FR-vacl-3.
 */
export function editorMarkup(model, toggle = null) {
  const warning = `<p class="note pol-warning">${esc(EVERY_DEVICE_STATEMENT)}</p>`;

  if (model.state !== "document") {
    const title = model.id
      ? `<h2 class="frame-title"><span class="mono">${esc(model.id)}</span> · policy document</h2>`
      : `<h2 class="frame-title">Policy document</h2>`;
    const sentence = model.state === "unselected"
      ? "Select a tailnet to read the policy document that its control server holds."
      : model.sentence;
    return (
      `<div class="frame pol-region pol-idle"><div class="frame-head">${title}</div>${warning}` +
      noteMarkup(sentence) +
      detailMarkup(model.rejection) +
      detailMarkup(model.detail) +
      `</div>`
    );
  }

  const chip = `<span class="chip mono"${model.edited ? "" : " hidden"}>edited</span>`;
  const etag = model.etag ? `<span class="chip mono">etag ${esc(model.etag)}</span>` : "";
  const readOnly = model.readOnly ? " readonly" : "";
  const showVisual = toggle && toggle.view === "visual";
  const body = showVisual
    ? visualMarkup(
        toggle.sections,
        toggle.nav,
        toggle.pendingRemoval,
        toggle.baseSections,
        model.kind,
        { pending: toggle.testsPending, answer: toggle.testsAnswer },
        model.readOnly,
      )
    : `<div class="pol-ed">` +
      `<div class="pol-bar"><span class="pol-name mono">${esc(model.id)} &middot; policy.hujson</span>${chip}</div>` +
      `<div class="pol-code">${gutterMarkup(model.lines)}` +
      // The rows attribute holds the line count, therefore the text area needs no
      // scrolling box of its own and the line numbers stay beside their lines.
      `<textarea class="pol-doc mono"${readOnly} rows="${model.lines}" spellcheck="false" wrap="off" aria-label="The policy document of ${esc(model.id)}">${esc(model.text)}</textarea>` +
      `</div></div>`;
  return (
    `<div class="frame pol-region"><div class="frame-head"><h2 class="frame-title"><span class="mono">${esc(model.id)}</span> · policy document</h2></div>${warning}` +
    noteMarkup(model.sentence) +
    detailMarkup(model.rejection) +
    detailMarkup(model.detail) +
    (toggle ? toggleMarkup(toggle) : "") +
    body +
    (etag ? `<div class="pol-meta">${etag}</div>` : "") +
    actionsMarkup(actionsModel(model)) +
    resultMarkup(resultModel(model)) +
    `</div>`
  );
}

/**
 * createPolicyState returns the model of the policy view.
 *
 * options.request sends one request. It takes the route, the method, and the body, and it
 * rejects with the message that the daemon stated and the status in the field status. A
 * test replaces it.
 *
 * The model holds the list of GET /api/policy, and one entry per tailnet that the operator
 * opened. An entry holds the document of the read, the text of the operator, the message
 * of a failed read, and the stage of the two actions.
 * The validate action and the push action each send one request. Neither one sends a
 * second request after a failure, because an automatic retry against a rate limit of the
 * control server makes that limit worse.
 */
export function createPolicyState(options = {}) {
  const request = options.request || ((route, method, body) => requestJSON(route, method, body));

  let list = null;
  let selectedId = null;
  const entries = new Map();

  function entryOf(id) {
    let entry = entries.get(id);
    if (!entry) {
      entry = {
        loaded: false, base: "", text: "", etag: "", writeAvailable: false, writeReason: "", error: "", stage: "read", result: "",
        // testsFailed is true when the last validate failed because an assertion of the
        // tests section failed. The result region states that reason apart from a
        // document error, per FR-vadv-16.
        testsFailed: false,
        // warning is true when the last validate passed and the control server stated a
        // warning. The stage stays validated, therefore Push stays available, per
        // FR-vadv-18.
        warning: false,
        // view holds "text" or "visual", per FR-vacl-1. sections holds the last answer
        // of POST .../sections, and sectionsError names the parse error of the last
        // attempt to open Visual, per FR-vacl-2, or the message of a failed edit to a
        // named-set section. sectionsPending is true while a sections request runs,
        // sectionsSent holds the text of that request, and sectionsAgain is true when the
        // text changed while the request ran, which asks loadSections for one more
        // request.
        // nav names the named-set section (Groups, Hosts, Tag owners, IP sets) the
        // section nav shows, per FR-vacl-5, and pendingRemoval holds the removal that
        // FR-vacl-6 paused for confirmation, or null. baseSections holds the sections
        // of the document the console read, captured the first time loadSections
        // parses that exact text, so the rule list marks a staged row with no second
        // request. See ruleRows. sectionsText holds the text that sections describes,
        // or null before the first parse. push reads it to know whether sections
        // describes the document that the control server accepted.
        view: "text", sections: null, sectionsError: "", sectionsPending: false,
        sectionsSent: "", sectionsAgain: false,
        nav: "", pendingRemoval: null, baseSections: null, sectionsText: null,
        // testsPending is true while the Tests section's Run action runs, and
        // testsAnswer holds its last answer, or null before a run. These fields sit
        // apart from stage and result, so a run of the tests advances no stage. Validate
        // alone advances the stage, and a failed assertion holds it at validate-failed,
        // per FR-vadv-14.
        testsPending: false, testsAnswer: null,
      };
      entries.set(id, entry);
    }
    return entry;
  }

  /**
   * rest returns the entry to the stage read, which disables the push. It clears the
   * parse error of the last attempt to open Visual, because that error covers text the
   * entry no longer holds. It also clears the last Tests answer, because that answer
   * covers the assertions of the text the entry no longer holds.
   */
  function rest(entry) {
    entry.stage = "read";
    entry.result = "";
    entry.testsFailed = false;
    entry.warning = false;
    entry.sectionsError = "";
    entry.testsAnswer = null;
  }

  /**
   * readSections sends the text of one entry to POST .../sections once, and it applies
   * the answer that covers that text. An answer that covers text the entry no longer
   * holds changes nothing, because loadSections sends one more request for the text that
   * the entry holds now.
   */
  async function readSections(entry, id) {
    const sent = entry.text;
    entry.sectionsSent = sent;
    try {
      const answer = await request(policySectionsRoute(id), "POST", { document: sent });
      if (entry.text !== sent) {
        return;
      }
      entry.sections = answer;
      entry.sectionsText = sent;
      entry.sectionsError = "";
      entry.view = "visual";
      // sent equal to base means this answer describes the document the console read, so
      // it doubles as the baseline the rule list compares against. This sends no second
      // request; see the entry.baseSections field comment.
      if (sent === entry.base) {
        entry.baseSections = answer;
      }
    } catch (err) {
      if (entry.text !== sent) {
        return;
      }
      entry.sectionsError = messageOf(err);
    }
  }

  return {
    /** rows returns one row per tailnet of the list, with the selection marked. */
    rows() {
      // GET /api/policy reaches no control server, so a read alone states that the control
      // server refuses the credential, or that it takes no write.
      return policyRows(list, selectedId).map((row) => {
        const entry = entries.get(row.id);
        if (row.tone !== "ok" || !entry) {
          return row;
        }
        if (readFailure(entry.error).kind === "credential-refused") {
          return { ...row, tone: "crit", word: "credential rejected" };
        }
        return entry.loaded && !entry.writeAvailable ? { ...row, tone: "warn", word: "read only" } : row;
      });
    },

    /** body returns the answer of GET /api/policy, or null before the first read. */
    body() {
      return list;
    },

    /** selected returns the identifier that the operator selected, or null. */
    selected() {
      return selectedId;
    },

    /** entry returns the document, the text, and the failure of one identifier. */
    entry(id) {
      return entryOf(id);
    },

    /**
     * setList takes one answer of GET /api/policy.
     *
     * setList keeps the text of the operator, because the console removes no edit of its
     * own. It drops the selection when the answer no longer holds the tailnet.
     */
    setList(body) {
      list = body;
      const known = new Set(policyRows(list, null).map((row) => row.id));
      if (selectedId !== null && !known.has(selectedId)) {
        selectedId = null;
      }
    },

    /** setDocument takes one answer of GET /api/policy/{id}. */
    setDocument(id, body) {
      const entry = entryOf(id);
      entry.loaded = true;
      entry.error = "";
      entry.base = (body && body.document) || "";
      entry.text = entry.base;
      entry.etag = (body && body.etag) || "";
      entry.writeAvailable = Boolean(body && body.write_available);
      entry.writeReason = (body && body.reason) || "";
      entry.baseSections = null;
      rest(entry);
    },

    /** setError states the message that a failed read returned, word for word. */
    setError(id, message) {
      const entry = entryOf(id);
      entry.error = String(message === null || message === undefined ? "" : message);
    },

    /**
     * setText replaces the text of the operator. It sends nothing.
     *
     * An edit returns the entry to the stage read, therefore an edit after a validate that
     * passed disables the push again. The behaviour rule of
     * features/08-upstream-policy.md requires that.
     */
    setText(id, text) {
      const entry = entryOf(id);
      if (entry.text === text) {
        return;
      }
      entry.text = text;
      rest(entry);
    },

    /**
     * discard returns the text to the document that the console read, per FR-vacl-15.
     *
     * It also returns the sections to baseSections, the sections of that same document,
     * so the visual editor's matrix, rule list, and staged summary read the read
     * document too, with no second request against POST .../sections.
     */
    discard(id) {
      const entry = entryOf(id);
      entry.text = entry.base;
      if (entry.baseSections) {
        entry.sections = entry.baseSections;
        entry.sectionsText = entry.base;
      }
      rest(entry);
    },

    /** edited reports whether the text differs from the document of the read. */
    edited(id) {
      const entry = entryOf(id);
      return entry.text !== entry.base;
    },

    /** select marks one identifier, and null marks none. It opens no request. */
    select(id) {
      selectedId = id;
    },

    /** setView switches between the Text editor and the Visual editor. It sends no request. */
    setView(id, view) {
      entryOf(id).view = view;
    },

    /**
     * selectNav switches which named-set section the section nav shows, per FR-vacl-5.
     * Selecting the section the operator already selected closes it. selectNav sends
     * no request, because entry.sections already holds every section's entries, and it
     * discards a removal FR-vacl-6 paused for confirmation in the section it leaves.
     */
    selectNav(id, nav) {
      const entry = entryOf(id);
      entry.nav = entry.nav === nav ? "" : nav;
      entry.pendingRemoval = null;
    },

    /**
     * editSection applies one edit to a named-set section through
     * POST .../sections/edit, then re-reads POST .../sections so the section nav draws
     * the new state. Per features/12-visual-acl-editor.md's Interfaces section, the
     * console holds the huJSON text as the single source of truth: it sends the current
     * text plus the edit, replaces the staged text with the answer, then re-parses it.
     * editSection sends one request, and it states the message of a refusal in
     * sectionsError rather than throwing, so a caller never needs a second catch.
     */
    async editSection(id, section, op, extra) {
      const entry = entryOf(id);
      const body = { document: entry.text, section, op, ...extra };
      try {
        const answer = await request(policySectionsEditRoute(id), "POST", body);
        this.setText(id, answer.document);
        await this.loadSections(id);
      } catch (err) {
        entry.sectionsError = messageOf(err);
      }
    },

    /** addSetEntry adds a new key to a named-set section, per FR-vacl-5. value is the
     *  member list for every section but Hosts, and the address for Hosts. value passes
     *  through as it is, because requestJSON serializes the whole body once. */
    addSetEntry(id, section, key, value) {
      return this.editSection(id, section, "add", { key, entry: value });
    },

    /** renameSetEntry changes the key of one entry and keeps its value, per FR-vacl-5. */
    renameSetEntry(id, section, oldKey, newKey) {
      return this.editSection(id, section, "rename", { key: oldKey, new_key: newKey });
    },

    /** replaceSetValue replaces the value of one entry, keeping its key, per FR-vacl-5.
     *  Adding or removing one member of a group, a tag owner mapping, or an IP set, and
     *  changing a host alias's address, each replace the whole value this way. */
    replaceSetValue(id, section, key, value) {
      return this.editSection(id, section, "replace", { key, entry: value });
    },

    /**
     * removeSetEntry removes one entry of a named-set section, per FR-vacl-5.
     *
     * REFERENCE_CHECKED_SECTIONS names Groups and Tag owners: removing an entry of
     * either one first checks entry.sections for a rule that names it. A referencing
     * rule pauses the removal in entry.pendingRemoval and sends no request, per
     * FR-vacl-6; confirmRemoval applies it. An entry no rule references, and every
     * entry of Hosts and IP sets, removes at once.
     */
    removeSetEntry(id, section, key) {
      const entry = entryOf(id);
      if (REFERENCE_CHECKED_SECTIONS.has(section)) {
        const rules = referencingRules(entry.sections, key);
        if (rules.length > 0) {
          entry.pendingRemoval = { section, key, rules };
          return Promise.resolve();
        }
      }
      return this.editSection(id, section, "remove", { key });
    },

    /** cancelRemoval discards a removal FR-vacl-6 paused for confirmation. It sends no
     *  request. */
    cancelRemoval(id) {
      entryOf(id).pendingRemoval = null;
    },

    /** confirmRemoval applies a removal that FR-vacl-6 paused for confirmation.
     *  Confirming removes the entry alone; the rule that named it stays. */
    async confirmRemoval(id) {
      const entry = entryOf(id);
      const pending = entry.pendingRemoval;
      entry.pendingRemoval = null;
      if (!pending) {
        return;
      }
      await this.editSection(id, pending.section, "remove", { key: pending.key });
    },

    /**
     * loadSections sends the staged text to POST .../sections, per FR-vacl-2 and
     * FR-vacl-3. On success, it switches the entry to the visual view and it holds the
     * parsed sections. On a parse failure, it keeps the entry on the text view and it
     * states the parse error inline, because the visual editor cannot draw a document
     * it cannot parse. loadSections holds one request at a time, and it starts no second
     * request while the first one runs.
     * The operator edits the text while the request runs, therefore loadSections reads
     * the text again when the answer arrives. A text that changed applies neither the
     * sections nor the error of the stale answer.
     * A second call of loadSections that carries a text the running request does not
     * cover makes the running request send one more request, for the text that the entry
     * holds now. editSection makes that second call after it stages an edit, therefore an
     * edit that the operator stages while a read runs reaches the sections, rather than
     * leaving the section nav on the state of the document before that edit.
     * A keystroke of the Text editor makes no such call, because the console starts no
     * request of its own; the operator reaches the sections again through the Visual
     * control.
     */
    async loadSections(id) {
      const entry = entryOf(id);
      if (entry.sectionsPending) {
        // The running request covers the text of this call when the two texts are equal,
        // therefore a second request states nothing more. A text that differs asks the
        // running request for one more request instead.
        if (entry.text !== entry.sectionsSent) {
          entry.sectionsAgain = true;
        }
        return;
      }
      entry.sectionsPending = true;
      try {
        do {
          entry.sectionsAgain = false;
          await readSections(entry, id);
        } while (entry.sectionsAgain);
      } finally {
        entry.sectionsPending = false;
      }
    },

    /**
     * stageMatrixClick applies the edit that one click on a matrix square stages, per
     * FR-vacl-8 and FR-vacl-9.
     *
     * id is the tailnet identifier, and from and to name the row's source and the
     * column's destination. stageMatrixClick sends one edit request for an add, or one
     * request per removal for a remove, each one against the document text that the
     * previous request returned, because /sections/edit is stateless and every request
     * after the first must see the earlier request's result. It sends no request for
     * an inert square. After the last edit, it reads the sections again, per the Interfaces
     * section of features/12-visual-acl-editor.md.
     */
    async stageMatrixClick(id, from, to) {
      const entry = entryOf(id);
      if (!entry.sections) {
        return;
      }
      const plan = matrixClickPlan(entry.sections, from, to);
      if (!plan) {
        return;
      }
      if (plan.op === "add") {
        const answer = await request(policySectionsEditRoute(id), "POST", {
          document: entry.text,
          section: plan.section,
          op: "add",
          entry: plan.entry,
        });
        entry.text = answer.document;
      } else {
        for (const removal of plan.removals) {
          const answer = await request(policySectionsEditRoute(id), "POST", {
            document: entry.text,
            section: removal.section,
            op: "remove",
            index: removal.index,
          });
          entry.text = answer.document;
        }
      }
      rest(entry);
      await this.loadSections(id);
    },

    /**
     * stageRuleRemove removes one entry of the rule list, per the row's section and
     * index. It sends one request, then reads the sections again so the row leaves the
     * list.
     */
    async stageRuleRemove(id, section, index) {
      const entry = entryOf(id);
      const answer = await request(policySectionsEditRoute(id), "POST", {
        document: entry.text,
        section,
        op: "remove",
        index,
      });
      entry.text = answer.document;
      rest(entry);
      await this.loadSections(id);
    },

    /**
     * stageRuleReplace replaces one entry of the rule list with nextEntry, at the row's
     * section and index. The port edit and the capability edit of the rule list both
     * call this, each with the entry that ruleEntryWithPorts, removeGrantCapability, or
     * renameGrantCapability returned.
     */
    async stageRuleReplace(id, section, index, nextEntry) {
      const entry = entryOf(id);
      const answer = await request(policySectionsEditRoute(id), "POST", {
        document: entry.text,
        section,
        op: "replace",
        index,
        entry: nextEntry,
      });
      entry.text = answer.document;
      rest(entry);
      await this.loadSections(id);
    },

    /**
     * stageListAdd adds a new entry to a list-shaped section such as ssh, per
     * FR-vadv-5. It sends one request, then reads the sections again so the list draws
     * the new row.
     */
    stageListAdd(id, section, entry) {
      return this.editSection(id, section, "add", { entry });
    },

    /** addAutoApproverRoute adds one route to the auto-approvers section, keyed by
     *  cidr, per FR-vadv-6 and FR-vadv-7. */
    addAutoApproverRoute(id, cidr, approvers) {
      return this.editSection(id, "autoApprovers.routes", "add", { key: cidr, entry: approvers });
    },

    /** replaceAutoApproverRoute replaces the approver list of one route, keeping its
     *  cidr, per FR-vadv-7. */
    replaceAutoApproverRoute(id, cidr, approvers) {
      return this.editSection(id, "autoApprovers.routes", "replace", { key: cidr, entry: approvers });
    },

    /** removeAutoApproverRoute removes one route from the auto-approvers section, per
     *  FR-vadv-7. */
    removeAutoApproverRoute(id, cidr) {
      return this.editSection(id, "autoApprovers.routes", "remove", { key: cidr });
    },

    /** setAutoApproverExitNode replaces the whole approver list of the exit node, per
     *  FR-vadv-7. The exit node carries no key, because it is a single field rather
     *  than a keyed collection. */
    setAutoApproverExitNode(id, approvers) {
      return this.editSection(id, "autoApprovers.exitNode", "replace", { entry: approvers });
    },

    /** loadList reads GET /api/policy. */
    async loadList() {
      this.setList(await request(POLICY_ROUTE));
    },

    /**
     * open selects one tailnet and reads its document.
     *
     * open reads the document once per selection, because a read reaches the control
     * server. It reads no document for a tailnet that holds no credential, and it states
     * the message of the daemon when the read fails.
     */
    async open(id) {
      selectedId = id;
      const row = this.rows().find((entry) => entry.id === id);
      if (row && row.word === "no credential") {
        return;
      }
      const entry = entryOf(id);
      if (entry.loaded || entry.error) {
        return;
      }
      try {
        this.setDocument(id, await request(policyDocumentRoute(id)));
      } catch (err) {
        this.setError(id, messageOf(err));
      }
    },

    /**
     * validate sends the text of the operator to POST /api/policy/{id}/validate.
     *
     * validate writes nothing on the control server. It sends one request, and it sends no
     * second request after a failure.
     * The operator edits while the request runs, therefore validate reads the text again
     * when the answer arrives. A text that changed leaves the entry in the stage read, and
     * the push stays disabled.
     */
    async validate(id) {
      const entry = entryOf(id);
      if (!entry.loaded) {
        return;
      }
      const sent = entry.text;
      entry.stage = "validating";
      entry.result = "";
      entry.testsFailed = false;
      entry.warning = false;
      try {
        const answer = await request(policyValidateRoute(id), "POST", { document: sent });
        if (entry.text !== sent) {
          return;
        }
        entry.stage = answer && answer.passed ? "validated" : "validate-failed";
        entry.result = (answer && answer.result) || "";
        entry.testsFailed = Boolean(answer && answer.tests_failed);
        entry.warning = Boolean(answer && answer.warning);
      } catch (err) {
        if (entry.text !== sent) {
          return;
        }
        entry.stage = "validate-error";
        entry.result = messageOf(err);
      }
    },

    /**
     * runTests sends the text of the operator to POST /api/policy/{id}/validate and
     * holds the answer for the Tests section to read, per FR-vadv-13.
     *
     * runTests touches no field of entry.stage or entry.result. The top Validate action
     * and the Push action read those two fields, therefore a run of the tests advances no
     * stage and it enables no push, per FR-vadv-14. runTests sends one request, and it
     * sends no second request while the previous one runs.
     * The operator edits while the request runs, therefore runTests reads the text
     * again when the answer arrives. A text that changed holds no answer of a document
     * the entry no longer holds.
     */
    async runTests(id) {
      const entry = entryOf(id);
      if (entry.testsPending) {
        return;
      }
      const sent = entry.text;
      entry.testsPending = true;
      try {
        const answer = await request(policyValidateRoute(id), "POST", { document: sent });
        if (entry.text !== sent) {
          return;
        }
        entry.testsAnswer = { passed: Boolean(answer && answer.passed), result: (answer && answer.result) || "" };
      } catch (err) {
        if (entry.text !== sent) {
          return;
        }
        entry.testsAnswer = { passed: false, result: messageOf(err) };
      } finally {
        entry.testsPending = false;
      }
    },

    /**
     * push sends the text of the operator to PUT /api/policy/{id}.
     *
     * push sends no request while the stage is not validated, which FR-policy-25 states.
     * It sends the ETag value of the read, and it sends none for a control server that
     * holds none.
     * A refusal with the status CONFLICT_STATUS moves the entry to the stage conflict. push
     * reads that status and never the message of the daemon.
     * push sends one request, and it sends no second request after a failure.
     */
    async push(id) {
      const entry = entryOf(id);
      if (entry.stage !== "validated") {
        return;
      }
      const body = { document: entry.text };
      if (entry.etag) {
        body.etag = entry.etag;
      }
      entry.stage = "pushing";
      entry.result = "";
      try {
        const answer = await request(policyDocumentRoute(id), "PUT", body);
        entry.base = answer && typeof answer.document === "string" ? answer.document : body.document;
        entry.text = entry.base;
        entry.etag = (answer && answer.etag) || "";
        entry.stage = "pushed";
        entry.sectionsError = "";
        // The document that the control server accepted is the new baseline. A null
        // baseline marks no row staged and names no staged edit. push therefore takes
        // the sections that the entry already holds, and it sends no second request.
        // An answer that rewrote the document describes a text that the console never
        // parsed. The baseline is then empty until loadSections parses that text.
        entry.baseSections = entry.sectionsText === entry.base ? entry.sections : null;
      } catch (err) {
        entry.stage = err && err.status === CONFLICT_STATUS ? "conflict" : "push-failed";
        entry.result = messageOf(err);
      }
    },

    /**
     * reread reads GET /api/policy/{id} again and it keeps the text of the operator.
     *
     * The operator compares their text against the document that the control server holds
     * now, therefore reread replaces the document of the read and it keeps the text. The
     * console removes no work of the operator to resolve a conflict.
     * A read that fails keeps the stage conflict, and it states the message of the failed
     * read. reread sends one request and no second request.
     */
    async reread(id) {
      const entry = entryOf(id);
      const kept = entry.text;
      try {
        const answer = await request(policyDocumentRoute(id));
        this.setDocument(id, answer);
        entry.text = kept;
      } catch (err) {
        entry.result = messageOf(err);
      }
    },
  };
}

// ---------------------------------------------------------------------------
// The input memory. It keeps the input of the operator across one draw.
// ---------------------------------------------------------------------------

/** FIELD_SELECTOR names every control of the Visual editor that holds operator input. It
 *  names no textarea, because the Text editor keeps its text in the state. */
const FIELD_SELECTOR = "input, select";

/**
 * viewKey states one draw of the policy view in one string.
 *
 * The two markup strings read the state alone, therefore two draws of one state produce
 * one key. draw compares the key of the tick to the key of the draw that the section
 * holds, and it builds no element when the two are equal.
 */
export function viewKey(listMarkup, editorMarkup) {
  return `${listMarkup}\n${editorMarkup}`;
}

/**
 * createInputMemory holds the text that the operator typed into the Visual editor, and the
 * field and the caret that the operator holds.
 *
 * The memory keys a field by its marker and by its position among the fields that carry
 * that marker, because a section draws one marker per row. A draw of one state draws the
 * same fields in the same order, therefore the key of a field is the same across that
 * draw. forget drops every value, and every action that changes the state calls it.
 */
export function createInputMemory() {
  let values = new Map();
  let held = null;
  return {
    /** hold takes the text of one field. */
    hold(key, value) {
      values.set(key, value);
    },

    /** holdFocus takes the field and the caret of the operator. */
    holdFocus(key, start, end) {
      held = { key, start, end };
    },

    /** value returns the text of one field, or null when the memory holds none. */
    value(key) {
      return values.has(key) ? values.get(key) : null;
    },

    /** focus returns the field and the caret of the operator, or null. */
    focus() {
      return held;
    },

    /** forget drops every value and the caret. */
    forget() {
      values = new Map();
      held = null;
    },
  };
}

/**
 * fieldMarker states what one field of the Visual editor is, out of the attributes that
 * the markup already carries. Two rows of one section carry one marker.
 *
 * The marker names no entry, therefore applyInputMemory tells two rows apart by the
 * position of the field alone. namedSetEntries sorts the entries, so an add, a rename, or
 * a removal moves a row to another position. Every one of those actions runs through
 * runAction, which calls forget before the answer arrives, therefore the memory holds no
 * key of the old order. An action that changes the entry list and calls no forget breaks
 * that, and the memory then returns the text of one entry into the row of another.
 */
function fieldMarker(node) {
  const act = node.getAttribute("data-act");
  if (act) {
    return `act:${act}`;
  }
  const add = node.getAttributeNames().find((name) => name.startsWith("data-add-"));
  return add || `class:${node.getAttribute("class") || ""}`;
}

/**
 * applyInputMemory binds every field of one draw to the memory, and it returns the text
 * and the caret that the memory holds.
 *
 * container holds the fields of the draw that the view built. The memory takes the text of
 * a field on three events of the operator:
 * - an input,
 * - a key,
 * - a focus.
 * The memory therefore holds text that no request carries yet. The restore itself moves
 * the focus, therefore it takes nothing while it runs.
 */
export function applyInputMemory(container, memory) {
  const ordinals = new Map();
  const held = memory.focus();
  let restoring = false;

  for (const node of container.querySelectorAll(FIELD_SELECTOR)) {
    const marker = fieldMarker(node);
    const ordinal = ordinals.get(marker) || 0;
    ordinals.set(marker, ordinal + 1);
    const key = `${marker}#${ordinal}`;

    const note = () => {
      if (restoring) {
        return;
      }
      memory.hold(key, node.value);
      memory.holdFocus(key, node.selectionStart, node.selectionEnd);
    };
    node.addEventListener("input", note);
    node.addEventListener("keyup", note);
    node.addEventListener("focus", note);

    const text = memory.value(key);
    if (text !== null && text !== node.value) {
      node.value = text;
    }
    if (held && held.key === key) {
      restoring = true;
      node.focus();
      if (node.setSelectionRange && typeof held.start === "number") {
        node.setSelectionRange(held.start, held.end);
      }
      restoring = false;
    }
  }
}

// ---------------------------------------------------------------------------
// The drawing. Everything below this line needs a document.
// ---------------------------------------------------------------------------

const state = createPolicyState({});

let redraw = () => {};

// listKey is the set of tailnets that the last list read covers. The view reads the list
// again when the daemon declares another set, and on no other tick.
let listKey = null;
let listPending = false;
let listError = "";

// caret holds the position of the operator inside the editor. A poll draws the region
// again, therefore the view returns the focus and the position that the poll took.
let caret = null;

// inputs holds the text of every Visual editor field that the operator did not stage yet.
// The Text editor keeps its text in the state, therefore the caret alone returns it. A
// Visual editor field keeps its text nowhere but the field, therefore a draw that builds
// the field again drops that text unless the memory returns it.
const inputs = createInputMemory();

// painted is the key of the draw that the section holds now. A poll draws on a timer, and
// the draw reads the state alone, therefore a tick that changes no state produces the same
// key. The view builds no element on such a tick, so it moves no field under the pointer
// of the operator and it drops no click.
let painted = null;

/** forget drops the position and the text that the operator held. An action that changes
 *  the state calls it, because the next draw states the result of that action. */
function forget() {
  caret = null;
  inputs.forget();
}

/** element builds one element with a class and a text. */
function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) {
    node.className = className;
  }
  if (text !== undefined) {
    node.textContent = text;
  }
  return node;
}

/** declaredKey states which tailnets the daemon declares, in one value. */
function declaredKey(snapshot) {
  const desired = snapshot.status && snapshot.status.desired;
  return Object.keys(desired || {}).sort().join(" ");
}

/** readList reads GET /api/policy when the declared tailnets change. */
function readList(snapshot) {
  const key = declaredKey(snapshot);
  if (listPending || key === listKey) {
    return;
  }
  listPending = true;
  state
    .loadList()
    .then(() => {
      listKey = key;
      listError = "";
    })
    .catch((err) => {
      listError = err && err.message ? err.message : String(err);
    })
    .finally(() => {
      listPending = false;
      redraw();
    });
}

/** drawGutter writes one line number per line of the text. */
function drawGutter(gutter, text) {
  gutter.replaceChildren();
  const lines = text.split("\n").length;
  for (let line = 1; line <= lines; line += 1) {
    gutter.append(element("div", undefined, String(line)));
  }
}

/** bindRows opens the tailnet that the operator selects, by pointer and by keyboard. */
function bindRows(holder) {
  for (const row of holder.querySelectorAll("[data-id]")) {
    const id = row.getAttribute("data-id");
    const open = () => {
      forget();
      state.open(id).then(redraw);
      redraw();
    };
    row.addEventListener("click", open);
    row.addEventListener("keydown", (event) => {
      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault();
        open();
      }
    });
  }
}

/**
 * runAction draws the busy state, and it draws the answer when the request returns.
 *
 * work is the promise of one action of the state. The operator starts every action, and
 * the view starts no timer, therefore the console sends no request of its own and it
 * repeats no request that failed.
 */
function runAction(work) {
  forget();
  redraw();
  work.then(redraw);
}

/** bindActions wires each control of the editor region to its action. */
function bindActions(holder, id) {
  const actions = {
    validate: () => runAction(state.validate(id)),
    push: () => runAction(state.push(id)),
    reread: () => runAction(state.reread(id)),
    discard: () => {
      state.discard(id);
      forget();
      redraw();
    },
  };
  for (const button of holder.querySelectorAll("[data-act]")) {
    const action = actions[button.getAttribute("data-act")];
    button.addEventListener("click", action);
  }
}

/**
 * bindToggle wires the Visual and the Text control to the state, per FR-vacl-1.
 *
 * Selecting Text switches the view and it sends no request, because the two editors
 * share one staged string. Selecting Visual sends the staged text to
 * POST .../sections, per FR-vacl-2.
 */
function bindToggle(holder, id) {
  for (const button of holder.querySelectorAll("[data-view]")) {
    const view = button.getAttribute("data-view");
    button.addEventListener("click", () => {
      if (view === "text") {
        state.setView(id, "text");
        forget();
        redraw();
        return;
      }
      runAction(state.loadSections(id));
    });
  }
}

/** scalarSection reports whether section maps a name to one address rather than to a
 *  member list, per NAMED_SET_SECTIONS. */
function scalarSection(section) {
  const config = NAMED_SET_SECTIONS.find((one) => one.key === section);
  return Boolean(config && config.scalar);
}

/** membersFromInput splits the operator's comma-separated text of the Add field into a
 *  member list, dropping every empty entry. */
function membersFromInput(text) {
  return text
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part !== "");
}

/** currentMembers returns the member list that entry.sections holds for key, so an
 *  add-member or a remove-member control replaces the whole value with the one member
 *  changed. */
function currentMembers(id, section, key) {
  const sections = state.entry(id).sections;
  const value = sections && sections[section] && sections[section][key];
  return Array.isArray(value) ? value : [];
}

/**
 * bindSectionNav wires each named-set nav row to state.selectNav, per FR-vacl-5. The
 * Rules row carries no data-nav attribute, so it wires nothing.
 */
function bindSectionNav(holder, id) {
  for (const row of holder.querySelectorAll("[data-nav]")) {
    const nav = row.getAttribute("data-nav");
    const select = () => {
      state.selectNav(id, nav);
      forget();
      redraw();
    };
    row.addEventListener("click", select);
    row.addEventListener("keydown", (event) => {
      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault();
        select();
      }
    });
  }
}

/**
 * bindNamedSetList wires the add, rename, remove, and member controls of the open
 * named-set section's entry list, per FR-vacl-5 and FR-vacl-6.
 */
function bindNamedSetList(holder, id) {
  const list = holder.querySelector(".setlist");
  if (!list) {
    return;
  }
  const section = list.getAttribute("data-section");

  const addKey = list.querySelector("[data-add-key]");
  const addValue = list.querySelector("[data-add-value]");
  const addButton = list.querySelector('.setadd [data-act="add-set"]');
  if (addButton) {
    addButton.addEventListener("click", () => {
      const key = addKey.value.trim();
      const raw = addValue.value.trim();
      if (!key || raw === "") {
        return;
      }
      const value = scalarSection(section) ? raw : membersFromInput(raw);
      runAction(state.addSetEntry(id, section, key, value));
    });
  }

  for (const entry of list.querySelectorAll(".setentry")) {
    const key = entry.getAttribute("data-key");

    const keyField = entry.querySelector(".setentry-key");
    const renameButton = entry.querySelector('[data-act="rename-set"]');
    if (renameButton && keyField) {
      renameButton.addEventListener("click", () => {
        const newKey = keyField.value.trim();
        if (!newKey || newKey === key) {
          return;
        }
        runAction(state.renameSetEntry(id, section, key, newKey));
      });
    }

    const removeButton = entry.querySelector('[data-act="remove-set"]');
    if (removeButton) {
      removeButton.addEventListener("click", () => {
        runAction(state.removeSetEntry(id, section, key));
      });
    }

    const cancelButton = entry.querySelector('[data-act="cancel-remove"]');
    if (cancelButton) {
      cancelButton.addEventListener("click", () => {
        state.cancelRemoval(id);
        forget();
        redraw();
      });
    }

    const confirmButton = entry.querySelector('[data-act="confirm-remove"]');
    if (confirmButton) {
      confirmButton.addEventListener("click", () => runAction(state.confirmRemoval(id)));
    }

    const addressField = entry.querySelector(".setentry-address");
    const saveButton = entry.querySelector('[data-act="save-value"]');
    if (saveButton && addressField) {
      saveButton.addEventListener("click", () => {
        runAction(state.replaceSetValue(id, section, key, addressField.value.trim()));
      });
    }

    const memberField = entry.querySelector("[data-add-member]");
    const addMemberButton = entry.querySelector('[data-act="add-member"]');
    if (addMemberButton && memberField) {
      addMemberButton.addEventListener("click", () => {
        const member = memberField.value.trim();
        if (!member) {
          return;
        }
        runAction(state.replaceSetValue(id, section, key, [...currentMembers(id, section, key), member]));
      });
    }

    for (const removeMemberButton of entry.querySelectorAll('[data-act="remove-member"]')) {
      const member = removeMemberButton.getAttribute("data-member");
      removeMemberButton.addEventListener("click", () => {
        const kept = currentMembers(id, section, key).filter((one) => one !== member);
        runAction(state.replaceSetValue(id, section, key, kept));
      });
    }
  }
}

/**
 * bindSSHList wires the add, edit, and remove controls of the SSH access section, per
 * FR-vadv-5. Editing the source, the destination, or the user list replaces the whole
 * field on change, in the manner of bindNamedSetList's member field. Editing the check
 * period validates it first through parseSSHCheckPeriod, and it states the message
 * inline on a bad value without staging anything, matching bindRuleList's port field.
 */
function bindSSHList(holder, id, sections) {
  const list = holder.querySelector('.setlist[data-section="ssh"]');
  if (!list) {
    return;
  }
  const entries = (sections && sections.ssh) || [];

  const srcField = list.querySelector("[data-add-src]");
  const dstField = list.querySelector("[data-add-dst]");
  const usersField = list.querySelector("[data-add-users]");
  const actionField = list.querySelector("[data-add-action]");
  const addButton = list.querySelector('.setadd [data-act="add-ssh"]');
  if (addButton) {
    addButton.addEventListener("click", () => {
      const src = membersFromInput(srcField.value);
      const dst = membersFromInput(dstField.value);
      const users = membersFromInput(usersField.value);
      if (src.length === 0 || dst.length === 0 || users.length === 0) {
        return;
      }
      runAction(state.stageListAdd(id, "ssh", { action: actionField.value, src, dst, users }));
    });
  }

  for (const row of list.querySelectorAll(".setentry")) {
    const index = Number(row.getAttribute("data-index"));
    const entry = entries[index];
    const message = row.querySelector(".ns-error");
    const replace = (field, value) => runAction(state.stageRuleReplace(id, "ssh", index, sshEntryWithField(entry, field, value)));

    const del = row.querySelector('[data-act="ssh-delete"]');
    if (del) {
      del.addEventListener("click", () => runAction(state.stageRuleRemove(id, "ssh", index)));
    }

    const rowSrc = row.querySelector('[data-act="ssh-src"]');
    if (rowSrc) {
      rowSrc.addEventListener("change", () => replace("src", membersFromInput(rowSrc.value)));
    }
    const rowDst = row.querySelector('[data-act="ssh-dst"]');
    if (rowDst) {
      rowDst.addEventListener("change", () => replace("dst", membersFromInput(rowDst.value)));
    }
    const rowUsers = row.querySelector('[data-act="ssh-users"]');
    if (rowUsers) {
      rowUsers.addEventListener("change", () => replace("users", membersFromInput(rowUsers.value)));
    }
    const rowAction = row.querySelector('[data-act="ssh-action"]');
    if (rowAction) {
      rowAction.addEventListener("change", () => replace("action", rowAction.value));
    }
    const checkPeriodField = row.querySelector('[data-act="ssh-checkperiod"]');
    if (checkPeriodField) {
      checkPeriodField.addEventListener("change", () => {
        const result = parseSSHCheckPeriod(checkPeriodField.value);
        if (result.error) {
          if (message) {
            message.textContent = result.error;
          }
          checkPeriodField.setAttribute("aria-invalid", "true");
          return;
        }
        replace("checkPeriod", result.value);
      });
    }
  }
}

/**
 * bindAutoApproversList wires the add-route, remove-route, and approver-list controls
 * of the auto-approvers section, per FR-vadv-6 and FR-vadv-7. Adding or removing one
 * approver of a route or of the exit node replaces the whole approver list, in the
 * manner of bindNamedSetList's member field.
 */
function bindAutoApproversList(holder, id, sections) {
  const list = holder.querySelector('.setlist[data-section="autoApprovers"]');
  if (!list) {
    return;
  }
  const autoApprovers = (sections && sections.autoApprovers) || {};
  const routes = autoApprovers.routes || {};
  const exitNode = autoApprovers.exitNode || [];

  const cidrField = list.querySelector("[data-add-cidr]");
  const addButton = list.querySelector('.setadd [data-act="add-route"]');
  if (addButton && cidrField) {
    addButton.addEventListener("click", () => {
      const cidr = cidrField.value.trim();
      if (!cidr) {
        return;
      }
      runAction(state.addAutoApproverRoute(id, cidr, []));
    });
  }

  for (const row of list.querySelectorAll(".setentry[data-cidr]")) {
    const cidr = row.getAttribute("data-cidr");
    const removeButton = row.querySelector('[data-act="remove-route"]');
    if (removeButton) {
      removeButton.addEventListener("click", () => runAction(state.removeAutoApproverRoute(id, cidr)));
    }
    bindApproverList(row, routes[cidr] || [], (next) => state.replaceAutoApproverRoute(id, cidr, next));
  }

  const exitRow = list.querySelector(".setentry[data-exit-node]");
  if (exitRow) {
    bindApproverList(exitRow, exitNode, (next) => state.setAutoApproverExitNode(id, next));
  }
}

/** bindApproverList wires the add-member and remove-member controls of one approver
 *  list, per FR-vadv-7. current is the approver list of the row that holder draws, and
 *  replace applies the whole list back to the state after an add or a remove. */
function bindApproverList(holder, current, replace) {
  const memberField = holder.querySelector("[data-add-member]");
  const addMemberButton = holder.querySelector('[data-act="add-member"]');
  if (addMemberButton && memberField) {
    addMemberButton.addEventListener("click", () => {
      const member = memberField.value.trim();
      if (!member) {
        return;
      }
      runAction(replace([...current, member]));
    });
  }
  for (const removeMemberButton of holder.querySelectorAll('[data-act="remove-member"]')) {
    const member = removeMemberButton.getAttribute("data-member");
    removeMemberButton.addEventListener("click", () => runAction(replace(current.filter((one) => one !== member))));
  }
}

/**
 * bindMatrix wires the reachability matrix to the state, per FR-vacl-7 to FR-vacl-9.
 *
 * The square is a button, so the pointer and the keyboard both reach it. Hovering or
 * focusing a square marks its row label and its column label alone, per FR-vacl-7, and
 * a click stages the add or the remove that matrixClickPlan names. An inert square carries
 * no data-from attribute, so bindMatrix wires it to no handler. bindMatrix also wires the
 * action that writes the default of the control server as a rule, per FR-vacl-20.
 */
function bindMatrix(holder, id) {
  const allowAll = holder.querySelector('[data-act="write-allow-all"]');
  if (allowAll) {
    allowAll.addEventListener("click", () => runAction(state.stageListAdd(id, "acls", ALLOW_ALL_ENTRY)));
  }
  const table = holder.querySelector(".ac-mtx");
  if (!table) {
    return;
  }
  const rowLabels = new Map([...table.querySelectorAll("th.row")].map((th) => [th.textContent, th]));
  const colLabels = new Map([...table.querySelectorAll("th.col")].map((th) => [th.textContent, th]));
  for (const button of table.querySelectorAll("button[data-from]")) {
    const from = button.getAttribute("data-from");
    const to = button.getAttribute("data-to");
    const mark = (on) => {
      const rowLabel = rowLabels.get(from);
      const colLabel = colLabels.get(to);
      if (rowLabel) {
        rowLabel.classList.toggle("hot", on);
      }
      if (colLabel) {
        colLabel.classList.toggle("hot", on);
      }
    };
    button.addEventListener("mouseenter", () => mark(true));
    button.addEventListener("mouseleave", () => mark(false));
    button.addEventListener("focus", () => mark(true));
    button.addEventListener("blur", () => mark(false));
    button.addEventListener("click", () => runAction(state.stageMatrixClick(id, from, to)));
  }
}

/**
 * syncActions draws the controls and the result of the editor region again.
 *
 * An edit changes the stage, therefore it changes which controls the operator reaches.
 * syncActions replaces the two regions beside the text area, so the caret of the operator
 * stays where it is. The two serializers escape every value that the control server and
 * the daemon reported, and a test asserts each one.
 */
function syncActions(holder, id) {
  const model = editorModel(state, id);
  const acts = holder.querySelector(".pol-acts");
  if (acts) {
    acts.outerHTML = actionsMarkup(actionsModel(model));
  }
  const result = holder.querySelector(".pol-result");
  if (result) {
    result.outerHTML = resultMarkup(resultModel(model));
  }
  bindActions(holder, id);
}

/**
 * bindEditor keeps the text of the operator and the position of the caret.
 *
 * The console edits no document for the operator, therefore the handler stores the text
 * word for word. It writes the line numbers and the edited state in place, so a keystroke
 * moves no caret.
 */
function bindEditor(holder, id) {
  const field = holder.querySelector("textarea");
  if (!field) {
    return;
  }
  const gutter = holder.querySelector(".pol-gut");
  const chip = holder.querySelector(".chip");

  field.addEventListener("input", () => {
    state.setText(id, field.value);
    caret = { start: field.selectionStart, end: field.selectionEnd };
    field.rows = field.value.split("\n").length;
    if (gutter) {
      drawGutter(gutter, field.value);
    }
    if (chip) {
      chip.hidden = !state.edited(id);
    }
    syncActions(holder, id);
  });
  field.addEventListener("blur", () => {
    if (field.isConnected) {
      caret = null;
    }
  });

  if (caret) {
    field.focus();
    field.setSelectionRange(caret.start, caret.end);
  }
}

/**
 * draw draws the policy view from one poll snapshot.
 *
 * The snapshot states which tailnets the daemon declares. The document of one tailnet
 * comes from GET /api/policy/{id}, which reaches the control server, therefore the view
 * reads it on a selection alone.
 *
 * The markup of the view reads the state alone, therefore a poll that changes no state
 * draws the same markup. draw compares that markup to the markup that the section holds,
 * and it builds no element when the two are equal. It therefore keeps the field that the
 * operator types into, and it keeps the control that the operator presses, per FR-vacl-1.
 * A draw that does build the region again returns the input of the operator out of the
 * memory, because a field of the Visual editor keeps its text nowhere but the field.
 */
function draw(section, snapshot) {
  redraw = () => draw(section, snapshot);

  if (snapshot.loading) {
    painted = null;
    section.replaceChildren();
    const card = element("div", "card");
    card.append(element("span", "label", "Loading"));
    card.append(element("p", "note", "The first poll has not returned."));
    section.append(card);
    return;
  }

  readList(snapshot);

  if (listError) {
    painted = null;
    section.replaceChildren();
    const card = element("div", "card");
    card.append(element("span", "label", "Policy"));
    card.append(element("p", "note", "The daemon did not answer the policy list."));
    card.append(element("p", "pol-detail mono", listError));
    section.append(card);
    return;
  }

  if (state.body() === null) {
    painted = null;
    section.replaceChildren();
    const card = element("div", "card");
    card.append(element("span", "label", "Loading"));
    card.append(element("p", "note", "The console reads the policy list."));
    section.append(card);
    return;
  }

  const empty = emptyStatement(state.body());
  if (empty) {
    painted = null;
    section.replaceChildren();
    const card = element("div", "card empty");
    card.append(element("span", "label", "Empty"));
    card.append(element("p", undefined, empty));
    section.append(card);
    return;
  }

  const selected = state.selected();
  const model = editorModel(state, selected);
  const toggle = selected ? toggleModel(state, selected) : null;
  const listMarkup = policyListMarkup(state.rows());
  const mainMarkup = editorMarkup(model, toggle);
  const key = viewKey(listMarkup, mainMarkup);
  if (key === painted && section.firstChild) {
    return;
  }
  painted = key;
  section.replaceChildren();

  const grid = element("div", "pol-grid");

  // The serializer escapes every value that the daemon reported, and a test asserts that.
  const list = element("div", "pol-side");
  list.innerHTML = listMarkup;
  bindRows(list);
  grid.append(list);

  const editor = element("div", "pol-main");
  editor.innerHTML = mainMarkup;
  if (selected) {
    bindToggle(editor, selected);
    bindMatrix(editor, selected);
    if (toggle.sections) {
      bindRuleList(editor, selected, ruleRows(toggle.sections, toggle.baseSections));
    }
    if (model.state === "document") {
      bindEditor(editor, selected);
      bindActions(editor, selected);
      bindSectionNav(editor, selected);
      bindNamedSetList(editor, selected);
      bindSSHList(editor, selected, toggle.sections);
      bindAutoApproversList(editor, selected, toggle.sections);
      bindNodeAttrsList(editor, selected, toggle.sections);
      bindPosturesList(editor, selected, toggle.sections);
      bindTestsList(editor, selected);
    }
  }
  grid.append(editor);

  section.append(grid);

  // The memory moves the focus, therefore it runs after the section holds the region.
  if (selected && model.state === "document") {
    applyInputMemory(editor, inputs);
  }
}

registerView("policy", draw);
