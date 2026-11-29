// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Executed only in the opaque frame by its standalone Websandbox bootstrap.
(() => {
  function element(tag, text) {
    const el = document.createElement(tag);
    if (text !== undefined) el.textContent = String(text);
    return el;
  }
  function render(node) {
    if (typeof node === "string") return document.createTextNode(node);
    const el = element(node.tag);
    if (node.binding) {
      el.textContent = "Loading…";
      const { name, args } = node.binding;
      window.Websandbox.default.connection.callRemoteMethod(name, args).then(table => {
        const view = element("table");
        const head = view.createTHead().insertRow();
        table.columns.forEach(col => head.append(element("th", col)));
        const body = view.createTBody();
        for (const values of table.rows) {
          const row = body.insertRow();
          values.forEach(value => row.append(element("td", value)));
        }
        el.replaceChildren(table.rows.length ? view : element("p", "No matching data."));
      }).catch(() => { el.textContent = "Report data unavailable."; });
    } else {
      node.children.forEach(child => el.append(render(child)));
    }
    return el;
  }
  function layout(event) {
    if (event.source !== parent || event.data?.type !== "console-layout") return;
    window.removeEventListener("message", layout);
    const style = element("style", "body{margin:12px;color:#eee;background:#131319;font:14px system-ui}section,div{margin-bottom:12px}h2,h3{margin:8px 0}table{border-collapse:collapse;width:100%}td,th{text-align:left;padding:5px 8px;border-bottom:1px solid #444}");
    document.head.append(style);
    document.body.replaceChildren(...event.data.nodes.map(render));
  }
  window.addEventListener("message", layout);
  parent.postMessage({type:"console-render-ready"}, "*");
})();
