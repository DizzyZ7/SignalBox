let historyRequest = 0;

function selectedHistoryEvent() {
  return new URLSearchParams(window.location.hash.slice(1)).get("event");
}

function clearHistoryPanel() {
  historyRequest += 1;
  $("eventHistoryPanel").hidden = true;
  $("eventHistoryMeta").textContent = "";
  $("eventHistoryTable").innerHTML = "";
}

function closeEventHistory() {
  clearHistoryPanel();
  window.history.replaceState(null, "", window.location.pathname + window.location.search);
}

function openEventHistory(id) {
  window.history.replaceState(null, "", `#event=${encodeURIComponent(id)}`);
  loadEventHistory(id, true);
}

function renderEventHistory(data) {
  const receipt = data.is_duplicate ? "Duplicate receipt (automatic delivery skipped)" : "Event received";
  $("eventHistoryMeta").textContent = `${receipt} · ${formatDate(data.received_at)} · ${data.event_id} · ${data.delivery_count} HTTP deliveries · ${data.attempt_count} completed attempts (queue counters)${data.has_more ? " · Showing latest 100 records" : ""}`;
  const labels = {
    queued: "Delivery queued", sent: "Delivered", failed: "Failed (final)", retry_scheduled: "Retry scheduled",
    lease_recovered: "Expired worker lease recovered (previous outcome unknown)",
    circuit_deferred: "Circuit open — deferred without an attempt",
    legacy_sent: "Legacy success (details unknown)", legacy_failed: "Legacy failure (retry unknown)",
    legacy_queued: "Legacy queue record (delivery unknown)", enqueue_failed: "Enqueue failed", replay_requested: "Replay request accepted", manual_retry_requested: "Manual retry request accepted",
  };
  const items = (data.items || []).slice().reverse();
  $("eventHistoryTable").innerHTML = items.length ? items.map((item) => `
    <tr>
      <td>${escapeHTML(formatDate(item.at))}</td>
      <td>${item.delivery_id ? `<code title="${escapeHTML(item.delivery_id)}">${escapeHTML(shortID(item.delivery_id))}</code>` : "—"}</td>
      <td>${escapeHTML(item.attempt ?? "—")}</td>
      <td>${escapeHTML(labels[item.kind] || "Unknown record")}</td>
      <td>${escapeHTML(item.http_status ?? "—")}</td>
      <td>${escapeHTML(formatDate(item.next_retry_at))}</td>
    </tr>`).join("") : `<tr><td colspan="6" class="empty">No HTTP delivery history recorded.</td></tr>`;
}

async function loadEventHistory(id, scroll = false) {
  clearHistoryPanel();
  if (!id || !settingsReady()) return;
  const request = historyRequest;
  $("eventHistoryPanel").hidden = false;
  $("eventHistoryMeta").textContent = "Loading HTTP delivery history…";
  if (scroll) $("eventHistoryPanel").scrollIntoView({ behavior: "smooth", block: "start" });
  try {
    const data = await api(`/v1/events/${encodeURIComponent(id)}/delivery-history`);
    if (request !== historyRequest) return;
    renderEventHistory(data);
  } catch {
    if (request !== historyRequest) return;
    $("eventHistoryMeta").textContent = "HTTP delivery history unavailable.";
  }
}
