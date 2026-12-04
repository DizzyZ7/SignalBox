let analyticsRequest = 0;

function clearDeliveryAnalytics() {
  analyticsRequest++;
  $("analyticsResults").hidden = true;
  for (const id of ["analyticsTotal","analyticsRate","analyticsTerminal","analyticsPending","analyticsP50","analyticsP95","analyticsAttempts","analyticsTrend","analyticsCodes","analyticsSources"]) {
    $(id).textContent = "";
  }
  $("analyticsMessage").textContent = "Select Refresh to load analytics.";
}

function analyticsRate(sent, failed) {
  const total = Number(sent) + Number(failed);
  return total > 0 ? (100 * Number(sent) / total).toFixed(1) + "%" : "—";
}

function analyticsDuration(seconds) {
  if (seconds == null || !Number.isFinite(Number(seconds))) return "—";
  return Number(seconds) < 60 ? Number(seconds).toFixed(2) + " s" : (Number(seconds) / 60).toFixed(1) + " min";
}

function analyticsRows(id, rows, columns, render) {
  $(id).innerHTML = rows.length ? rows.map(render).join("") : `<tr><td colspan="${columns}" class="empty">No records</td></tr>`;
}

function analyticsOutcomeCells(row) {
  return [row.total,row.sent,row.failed,row.outstanding,analyticsRate(row.sent,row.failed)].map(v=>`<td>${escapeHTML(v)}</td>`).join("");
}

function renderDeliveryAnalytics(data) {
  const j = data.jobs, a = data.activity;
  $("analyticsTotal").textContent = j.total;
  $("analyticsRate").textContent = analyticsRate(j.sent,j.failed);
  $("analyticsTerminal").textContent = `${j.sent} / ${j.failed}`;
  $("analyticsPending").textContent = `${j.pending} / ${j.processing}`;
  $("analyticsP50").textContent = analyticsDuration(j.p50_seconds);
  $("analyticsP95").textContent = analyticsDuration(j.p95_seconds);
  $("analyticsMessage").textContent = `${data.from} → ${data.to} · Sent / (sent + failed); latency includes queue and retry delays (${j.latency_samples} samples).`;
  $("analyticsAttempts").textContent = `Recorded results: ${a.recorded_results} · Known retries: ${a.known_retries} · Unnumbered results: ${a.unnumbered_results} · HTTP no response: ${a.http_no_response} · Legacy HTTP unknown: ${a.http_legacy_unknown} · Circuit deferrals: ${a.circuit_deferred} · Lease recoveries: ${a.lease_recovered} · Enqueue failures: ${a.enqueue_failed}`;
  analyticsRows("analyticsTrend",data.trend || [],6,row=>`<tr><td>${escapeHTML(new Date(row.bucket).toISOString())}</td>${analyticsOutcomeCells(row)}</tr>`);
  analyticsRows("analyticsCodes",data.http_codes || [],2,row=>`<tr><td>${escapeHTML(row.code)}</td><td>${escapeHTML(row.count)}</td></tr>`);
  analyticsRows("analyticsSources",data.sources || [],6,row=>`<tr><td><code>${escapeHTML(row.source_id)}</code></td>${analyticsOutcomeCells(row)}</tr>`);
  $("analyticsResults").hidden = false;
}

async function loadDeliveryAnalytics() {
  clearDeliveryAnalytics();
  if (!settingsReady()) {
    $("analyticsMessage").textContent = "Connect with an admin API key first.";
    return;
  }
  const request = analyticsRequest;
  const params = new URLSearchParams({period:$("analyticsPeriod").value,channel:$("analyticsChannel").value,source:$("analyticsSource").value.trim()});
  $("analyticsMessage").textContent = "Loading delivery analytics…";
  try {
    const data = await api(`/v1/deliveries/analytics?${params.toString()}`);
    if (request !== analyticsRequest) return;
    renderDeliveryAnalytics(data);
  } catch {
    if (request !== analyticsRequest) return;
    clearDeliveryAnalytics();
    $("analyticsMessage").textContent = "Analytics unavailable. Try a shorter period.";
  }
}
