let dlqRequest = 0;
let dlqOffset = 0;
const dlqLimit = 25;

function clearDeadLetters() {
  dlqRequest += 1;
  dlqOffset = 0;
  $("dlqTable").innerHTML = "";
  $("dlqMeta").textContent = "Select Refresh to load dead letters.";
  $("dlqPrev").disabled = true;
  $("dlqNext").disabled = true;
}

function deadLetterRow(item) {
  const status = item.redrive_id ? `Redriven (${item.redrive_status})` : item.source_active ? "Exhausted" : "Source disabled";
  const child = item.redrive_id ? `<code title="${escapeHTML(item.redrive_id)}">${escapeHTML(shortID(item.redrive_id))}</code>` : "—";
  const action = !item.redrive_id && item.source_active ? `<button class="secondary" data-redrive="${escapeHTML(item.id)}">Redrive</button>` : "—";
  const history = item.channel === "http" ? `<button class="secondary" data-dlq-history="${escapeHTML(item.event_id)}">History</button>` : "";
  return `<tr><td>${escapeHTML(status)}</td><td><code title="${escapeHTML(item.id)}">${escapeHTML(shortID(item.id))}</code></td><td>${escapeHTML(item.channel)}</td><td>${escapeHTML(item.attempts)} / ${escapeHTML(item.max_attempts)}</td><td>${escapeHTML(formatDate(item.updated_at))}</td><td>${child}</td><td><div class="action-row">${action}${history}</div></td></tr>`;
}

async function loadDeadLetters(offset = 0) {
  const request = ++dlqRequest;
  $("dlqTable").innerHTML = "";
  $("dlqPrev").disabled = true;
  $("dlqNext").disabled = true;
  if (!settingsReady()) {
    $("dlqMeta").textContent = "Connect with an admin API key first.";
    return;
  }
  $("dlqMeta").textContent = "Loading dead letters…";
  try {
    const data = await api(`/v1/deliveries/dead-letter?limit=${dlqLimit}&offset=${offset}`);
    if (request !== dlqRequest) return;
    dlqOffset = offset;
    const items = data.items || [];
    $("dlqTable").innerHTML = items.map(deadLetterRow).join("");
    $("dlqMeta").textContent = items.length ? `Showing ${offset + 1}–${offset + items.length} exhausted deliveries` : "No exhausted deliveries on this page.";
    $("dlqPrev").disabled = offset === 0;
    $("dlqNext").disabled = !data.has_more;
    $("dlqTable").querySelectorAll("[data-redrive]").forEach(button => {
      button.addEventListener("click", () => redriveDeadLetter(button));
    });
    $("dlqTable").querySelectorAll("[data-dlq-history]").forEach(button => {
      button.addEventListener("click", () => openEventHistory(button.dataset.dlqHistory));
    });
  } catch {
    if (request !== dlqRequest) return;
    $("dlqMeta").textContent = "Dead letter queue unavailable.";
  }
}

async function redriveDeadLetter(button) {
  if (!settingsReady() || button.disabled) return;
  if (!window.confirm("Create a new delivery with the original payload and destination? The receiver may see a duplicate.")) return;
  const request = dlqRequest;
  button.disabled = true;
  try {
    await api(`/v1/deliveries/${encodeURIComponent(button.dataset.redrive)}/redrive`, { method: "POST" });
    if (request !== dlqRequest) return;
    await loadDeadLetters(dlqOffset);
    if (settingsReady()) await Promise.all([loadDeliveries(), loadStats()]);
  } catch {
    if (request !== dlqRequest) return;
    $("dlqMeta").textContent = "Redrive could not be confirmed. Refresh before trying again.";
  } finally {
    button.disabled = false;
  }
}
