// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
"use strict";
const element = id => document.getElementById(id);
const file = element("file"), confirm = element("confirm"), report = element("report");
let review;
const results = element("results");
function clearResults() {
  element("copy").hidden = true;
  element("copy-status").textContent = "";
  results.hidden = true;
  results.tBodies[0].replaceChildren();
}

function templates() {
  const base = "api/files/template?kind=" + encodeURIComponent(element("kind").value);
  element("template").href = base;
  element("schema").href = base + "&schema=true";
}
templates();
element("kind").onchange = templates;

function reset() {
  review = undefined;
  confirm.value = "";
  element("review").hidden = true;
  element("apply").disabled = true;
  element("preview").disabled = !file.files.length;
}
file.onchange = () => { reset(); clearResults(); report.textContent = ""; };
confirm.oninput = () => { element("apply").disabled = confirm.value !== review?.confirmation; };

function download(blob, name) {
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

async function submit(apply) {
  const selected = file.files[0];
  if (!selected) return;
  file.disabled = element("apply").disabled = element("preview").disabled = confirm.disabled = true;
  try {
    const csrf = await fetch("api/files/csrf", {cache:"no-store"});
    if (!csrf.ok) throw new Error("Console login required.");
    const headers = {"X-CSRF-Token": (await csrf.json()).csrf_token};
    if (apply) Object.assign(headers, {
      "X-File-Confirm": confirm.value, "X-File-Digest": review.digest,
      "X-File-Batch": review.batch, "If-Match": review.etag
    });
    const mode = apply ? "apply" : "preview";
    const format = encodeURIComponent(selected.name.split(".").pop().toLowerCase());
    const response = await fetch("api/files/" + mode + "?format=" + format, {
      method:"POST", headers, body:selected, cache:"no-store"
    });
    if (!response.ok) throw new Error(response.status === 412 ? "Configuration changed. Preview again." :
      response.status === 400 ? (await response.text()).trim() : "Request failed (" + response.status + ").");
    let result;
    if (response.headers.get("Content-Type")?.startsWith("multipart/form-data")) {
      const parts = await response.formData();
      result = JSON.parse(parts.get("report"));
      download(parts.get("credentials"), "credentials.json");
    } else result = await response.json();
    report.textContent = [result.kind, ...Object.entries(result.counts).map(([action,count]) => action + ": " + count)].join(" · ");
    clearResults();
    for (const record of result.records) {
      const row = results.tBodies[0].insertRow();
      for (const value of [record.id, record.action, record.status || "Pending"]) {
        row.insertCell().textContent = value;
      }
    }
    results.hidden = false;
    element("copy").hidden = false;
    reset();
    if (!apply) {
      review = {...result, digest:response.headers.get("X-File-Digest"), etag:response.headers.get("ETag")};
      element("phrase").textContent = "Type " + review.confirmation;
      element("review").hidden = false;
      confirm.focus();
    } else file.value = "";
  } catch (error) {
    clearResults();
    report.textContent = error.message;
    if (!apply) reset();
  } finally {
    file.disabled = confirm.disabled = false;
    element("preview").disabled = !file.files.length;
    element("apply").disabled = !review || confirm.value !== review.confirmation;
  }
}
element("copy").onclick = async () => {
  const rows = Array.from(results.tBodies[0].rows, row =>
    Array.from(row.cells, cell => cell.textContent).join(" · "));
  try {
    await navigator.clipboard.writeText([report.textContent, ...rows].join("\n"));
    element("copy-status").textContent = "Summary copied.";
  } catch {
    element("copy-status").textContent = "Select and copy the summary above.";
  }
};
element("preview").onclick = () => submit(false);
element("apply").onclick = () => submit(true);

element("summary-export").onclick = async event => {
  event.preventDefault();
  try {
    const media = "application/vnd.metrum.router.structured+json";
    const response = await fetch(event.currentTarget.href, {
      headers: {Accept: media}, cache: "no-store"
    });
    if (!response.ok) throw new Error("Report download failed (" + response.status + ").");
    if (response.headers.get("Content-Type")?.split(";")[0] !== media) {
      throw new Error("The server did not return a structured report.");
    }
    download(await response.blob(), "ReportSummary.json");
  } catch (error) {
    report.textContent = error.message;
  }
};
