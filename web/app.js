/* Wi-Fi Drop — browser interface logic (vanilla JavaScript, no dependencies). */
(function () {
  "use strict";

  var MAX_CONCURRENT_UPLOADS = 2;
  var POLL_ONLINE_MS = 12000;
  var POLL_OFFLINE_MS = 4000;
  var NAME_REFRESH_DEBOUNCE_MS = 250;

  // Static, trusted icon markup. User-controlled text is never inserted with
  // innerHTML; it always goes through textContent.
  var ICONS = {
    check: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>',
    alert: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M10.3 3.9 2.6 17.2A2 2 0 0 0 4.3 20h15.4a2 2 0 0 0 1.7-2.8L13.7 3.9a2 2 0 0 0-3.4 0z"/><path d="M12 9v4.5"/><circle cx="12" cy="16.6" r="0.7" fill="currentColor" stroke="none"/></svg>',
    info: '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 11v5"/><circle cx="12" cy="7.9" r="0.7" fill="currentColor" stroke="none"/></svg>',
    close: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6 6 18"/></svg>',
    download: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 4v11m0 0-4.2-4.2M12 15l4.2-4.2"/><path d="M5 19h14"/></svg>'
  };

  var KIND_BY_EXTENSION = {
    jpg: "image", jpeg: "image", png: "image", gif: "image", webp: "image",
    heic: "image", heif: "image", svg: "image", bmp: "image", avif: "image", tiff: "image",
    mp4: "video", mov: "video", mkv: "video", webm: "video", avi: "video", m4v: "video", "3gp": "video",
    mp3: "audio", wav: "audio", flac: "audio", m4a: "audio", aac: "audio", ogg: "audio", opus: "audio",
    pdf: "pdf",
    doc: "doc", docx: "doc", txt: "doc", md: "doc", rtf: "doc", odt: "doc", pages: "doc", ppt: "doc", pptx: "doc",
    xls: "sheet", xlsx: "sheet", csv: "sheet", ods: "sheet", numbers: "sheet",
    zip: "archive", rar: "archive", "7z": "archive", tar: "archive", gz: "archive", bz2: "archive", xz: "archive", tgz: "archive"
  };

  var els = {};
  var state = {
    authenticated: false,
    unlocking: false,
    connection: "connecting",
    files: [],
    loaded: false,
    maxUploadBytes: 0,
    uploads: [],
    nextUploadId: 1,
    activeUploads: 0,
    pollTimer: null,
    refreshTimer: null,
    lastFetchAt: 0
  };
  var filesRequestId = 0;
  var dragDepth = 0;

  function $(id) {
    return document.getElementById(id);
  }

  function onReady() {
    els = {
      lockScreen: $("lock-screen"),
      unlockForm: $("unlock-form"),
      tokenInput: $("token-input"),
      lockError: $("lock-error"),
      unlockBtn: $("unlock-btn"),
      app: $("app"),
      connStatus: $("conn-status"),
      connLabel: $("conn-label"),
      lockBtn: $("lock-btn"),
      limitHint: $("limit-hint"),
      dropzone: $("dropzone"),
      fileInput: $("file-input"),
      uploadHead: $("upload-head"),
      uploadList: $("upload-list"),
      clearUploadsBtn: $("clear-uploads-btn"),
      refreshBtn: $("refresh-btn"),
      filesMeta: $("files-meta"),
      filesLoading: $("files-loading"),
      fileList: $("file-list"),
      emptyState: $("empty-state"),
      toasts: $("toasts")
    };
    bindEvents();
    init();
  }

  /* ---------- Small helpers ---------- */

  function formatBytes(n) {
    if (!isFinite(n) || n < 0) {
      return "0 B";
    }
    if (n < 1024) {
      return Math.round(n) + " B";
    }
    var units = ["KB", "MB", "GB", "TB"];
    var value = n / 1024;
    var index = 0;
    while (value >= 1024 && index < units.length - 1) {
      value /= 1024;
      index += 1;
    }
    var digits = value >= 100 ? 0 : value >= 10 ? 1 : 2;
    return value.toFixed(digits).replace(/\.0+$|(\.\d*[1-9])0+$/, "$1") + " " + units[index];
  }

  function formatDate(iso) {
    var date = new Date(iso);
    if (isNaN(date.getTime())) {
      return "";
    }
    var now = new Date();
    var sameDay = date.getFullYear() === now.getFullYear() && date.getMonth() === now.getMonth() && date.getDate() === now.getDate();
    if (sameDay) {
      return "Today, " + date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
    }
    if (date.getFullYear() === now.getFullYear()) {
      return date.toLocaleDateString(undefined, { month: "short", day: "numeric" });
    }
    return date.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
  }

  function extensionOf(name) {
    var dot = name.lastIndexOf(".");
    if (dot <= 0 || dot === name.length - 1) {
      return "";
    }
    return name.slice(dot + 1).toLowerCase();
  }

  function makeElement(tag, className, text) {
    var el = document.createElement(tag);
    if (className) {
      el.className = className;
    }
    if (text !== undefined) {
      el.textContent = text;
    }
    return el;
  }

  /* ---------- Start-up and session ---------- */

  async function init() {
    var params = new URLSearchParams(window.location.search);
    var error = params.get("error");
    var message = "";
    if (error) {
      history.replaceState(null, "", "/");
      if (error === "invalid-token") {
        message = "That access token is invalid or has expired. Scan the QR code again or enter the token printed in the terminal.";
      }
    }
    try {
      var res = await fetch("/api/session", { headers: { Accept: "application/json" }, cache: "no-store" });
      if (!res.ok) {
        throw new Error("HTTP " + res.status);
      }
      var data = await res.json();
      if (data && data.authenticated === true) {
        enterApp();
        return;
      }
    } catch (err) {
      message = "Can't reach the computer. Make sure Wi-Fi Drop is still running and this device is on the same Wi-Fi network.";
    }
    showLock(message);
  }

  function setLockError(message) {
    els.lockError.textContent = message || "";
    els.lockError.hidden = !message;
  }

  function showLock(message) {
    state.authenticated = false;
    filesRequestId += 1;
    stopPolling();
    clearTimeout(state.refreshTimer);
    state.refreshTimer = null;
    abortUploads();
    state.files = [];
    state.loaded = false;
    state.connection = "connecting";
    els.app.hidden = true;
    els.lockScreen.hidden = false;
    // Drop any rendered file data so nothing sensitive stays in the DOM.
    els.fileList.replaceChildren();
    els.fileList.hidden = true;
    els.emptyState.hidden = true;
    els.filesLoading.hidden = true;
    els.filesMeta.textContent = "";
    setLockError(message);
    els.tokenInput.value = "";
    if (document.activeElement && els.app.contains(document.activeElement)) {
      document.activeElement.blur();
    }
    els.tokenInput.focus();
  }

  function enterApp() {
    state.authenticated = true;
    els.lockScreen.hidden = true;
    els.app.hidden = false;
    if (document.activeElement === els.tokenInput) {
      els.tokenInput.blur();
    }
    setLockError("");
    setConnection("connecting");
    els.filesMeta.textContent = "Loading…";
    els.filesLoading.hidden = false;
    els.fileList.hidden = true;
    els.emptyState.hidden = true;
    updateLimitHint();
    renderUploads();
    loadFiles();
    startPolling();
  }

  function handleSessionLost(message) {
    if (!state.authenticated) {
      return;
    }
    showLock(message || "Your session has ended. Scan the QR code again or enter the access token.");
  }

  /* ---------- Lock screen ---------- */

  async function onUnlockSubmit(event) {
    event.preventDefault();
    if (state.unlocking) {
      return;
    }
    var token = els.tokenInput.value.trim();
    if (!token) {
      setLockError("Enter the access token shown in the Wi-Fi Drop terminal.");
      els.tokenInput.focus();
      return;
    }
    state.unlocking = true;
    els.unlockBtn.disabled = true;
    els.unlockBtn.textContent = "Unlocking…";
    setLockError("");

    var succeeded = false;
    try {
      var res = await fetch("/api/session", {
        method: "POST",
        headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify({ token: token }),
        cache: "no-store"
      });
      if (res.ok) {
        succeeded = true;
      } else if (res.status === 401) {
        setLockError("That access token isn't right. Check the terminal and try again.");
      } else {
        setLockError("Couldn't unlock right now. Please try again.");
      }
    } catch (err) {
      setLockError("Can't reach the computer. Check that Wi-Fi Drop is running and you're on the same Wi-Fi network.");
    }

    state.unlocking = false;
    els.unlockBtn.disabled = false;
    els.unlockBtn.textContent = "Unlock";
    if (succeeded) {
      els.tokenInput.value = "";
      enterApp();
    } else if (!els.lockError.hidden) {
      els.tokenInput.focus();
      els.tokenInput.select();
    }
  }

  async function onLockClick() {
    if (!state.authenticated) {
      return;
    }
    els.lockBtn.disabled = true;
    try {
      await fetch("/api/logout", {
        method: "POST",
        headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: "{}",
        cache: "no-store"
      });
    } catch (err) {
      // Locking the interface locally is still the right thing to do.
    }
    els.lockBtn.disabled = false;
    showLock("Session locked. Scan the QR code or enter the access token to reconnect.");
  }

  /* ---------- Connection status and file listing ---------- */

  function setConnection(next) {
    state.connection = next;
    els.connStatus.dataset.state = next;
    if (next === "online") {
      els.connLabel.textContent = "Connected";
      els.connStatus.title = "Connected to the computer";
    } else if (next === "offline") {
      els.connLabel.textContent = "Offline";
      els.connStatus.title = "Can't reach the computer — retrying automatically";
    } else {
      els.connLabel.textContent = "Connecting…";
      els.connStatus.title = "Checking the connection";
    }
  }

  function updateLimitHint() {
    if (state.maxUploadBytes > 0) {
      els.limitHint.textContent = "Up to " + formatBytes(state.maxUploadBytes) + " per file";
    } else {
      els.limitHint.textContent = "";
    }
  }

  function setRefreshing(busy) {
    els.refreshBtn.disabled = busy;
    els.refreshBtn.classList.toggle("is-busy", busy);
  }

  async function loadFiles(options) {
    options = options || {};
    var manual = Boolean(options.manual);
    var requestId = ++filesRequestId;
    if (manual) {
      setRefreshing(true);
    }
    try {
      var res = await fetch("/api/files", { headers: { Accept: "application/json" }, cache: "no-store" });
      if (requestId !== filesRequestId) {
        return false;
      }
      if (res.status === 401) {
        handleSessionLost("Your session has ended. Scan the QR code again or enter the access token.");
        return false;
      }
      if (!res.ok) {
        throw new Error("HTTP " + res.status);
      }
      var data = await res.json();
      if (requestId !== filesRequestId) {
        return false;
      }
      if (!state.authenticated) {
        return false;
      }
      state.files = Array.isArray(data.files) ? data.files.filter(function (f) {
        return f && typeof f.name === "string";
      }) : [];
      state.maxUploadBytes = typeof data.maxUploadBytes === "number" ? data.maxUploadBytes : 0;
      state.loaded = true;
      state.lastFetchAt = Date.now();
      updateLimitHint();
      setConnection("online");
      renderFiles();
      return true;
    } catch (err) {
      if (requestId !== filesRequestId) {
        return false;
      }
      setConnection("offline");
      if (manual) {
        toast("Couldn't refresh the file list. Check the connection and try again.", "error");
      }
      if (!state.loaded) {
        els.filesLoading.hidden = true;
        els.fileList.hidden = true;
        els.emptyState.hidden = true;
        els.filesMeta.textContent = "Can't load files — retrying…";
      }
      return false;
    } finally {
      if (manual) {
        setRefreshing(false);
      }
    }
  }

  function renderFiles() {
    els.filesLoading.hidden = true;
    var files = state.files;
    els.fileList.replaceChildren();
    var total = 0;
    for (var i = 0; i < files.length; i += 1) {
      total += Number(files[i].size) || 0;
    }
    if (files.length === 0) {
      els.fileList.hidden = true;
      els.emptyState.hidden = false;
      els.filesMeta.textContent = "No files yet";
      return;
    }
    els.emptyState.hidden = true;
    els.fileList.hidden = false;
    var fragment = document.createDocumentFragment();
    for (var j = 0; j < files.length; j += 1) {
      fragment.appendChild(buildFileRow(files[j]));
    }
    els.fileList.appendChild(fragment);
    els.filesMeta.textContent = files.length + (files.length === 1 ? " file" : " files") + " · " + formatBytes(total);
  }

  function buildFileRow(file) {
    var name = file.name;
    var extension = extensionOf(name);
    var kind = KIND_BY_EXTENSION[extension] || "file";

    var row = makeElement("li", "file-item");

    var badge = makeElement("span", "file-badge", extension ? extension.slice(0, 4).toUpperCase() : "FILE");
    badge.dataset.kind = kind;
    badge.setAttribute("aria-hidden", "true");

    var info = makeElement("div", "file-info");
    var nameEl = makeElement("span", "file-name", name);
    nameEl.title = name;
    var size = typeof file.size === "number" ? file.size : 0;
    var metaParts = [formatBytes(size)];
    var modified = formatDate(file.modified);
    if (modified) {
      metaParts.push(modified);
    }
    info.appendChild(nameEl);
    info.appendChild(makeElement("span", "file-meta", metaParts.join(" · ")));

    var link = makeElement("a", "download-btn");
    link.href = "/api/files/" + encodeURIComponent(name);
    link.download = name;
    link.setAttribute("aria-label", "Download " + name);
    link.innerHTML = ICONS.download + "<span>Download</span>";

    row.appendChild(badge);
    row.appendChild(info);
    row.appendChild(link);
    return row;
  }

  /* ---------- Polling and connection events ---------- */

  function startPolling() {
    stopPolling();
    state.pollTimer = window.setTimeout(pollTick, POLL_ONLINE_MS);
  }

  function stopPolling() {
    if (state.pollTimer !== null) {
      window.clearTimeout(state.pollTimer);
      state.pollTimer = null;
    }
  }

  async function pollTick() {
    state.pollTimer = null;
    if (!state.authenticated) {
      return;
    }
    if (document.visibilityState === "visible") {
      await loadFiles();
    }
    if (state.authenticated) {
      var delay = state.connection === "online" ? POLL_ONLINE_MS : POLL_OFFLINE_MS;
      state.pollTimer = window.setTimeout(pollTick, delay);
    }
  }

  function refreshIfStale() {
    if (!state.authenticated || document.visibilityState !== "visible") {
      return;
    }
    if (Date.now() - state.lastFetchAt > 3000) {
      loadFiles();
    }
  }

  function onBrowserOnline() {
    if (state.authenticated) {
      loadFiles();
    }
  }

  function onBrowserOffline() {
    if (state.authenticated) {
      setConnection("offline");
    }
  }

  function scheduleRefresh() {
    window.clearTimeout(state.refreshTimer);
    state.refreshTimer = window.setTimeout(function () {
      state.refreshTimer = null;
      if (state.authenticated) {
        loadFiles();
      }
    }, NAME_REFRESH_DEBOUNCE_MS);
  }

  /* ---------- Uploads ---------- */

  function queueFiles(fileList) {
    if (!fileList || !fileList.length || !state.authenticated) {
      return;
    }
    for (var i = 0; i < fileList.length; i += 1) {
      var file = fileList[i];
      state.uploads.push({
        id: state.nextUploadId++,
        file: file,
        name: file.name || "file",
        size: typeof file.size === "number" ? file.size : 0,
        status: "queued",
        loaded: 0,
        pct: 0,
        error: "",
        finalName: "",
        renamed: false,
        xhr: null,
        refs: null
      });
    }
    renderUploads();
    pumpUploads();
  }

  function pumpUploads() {
    if (!state.authenticated) {
      return;
    }
    while (state.activeUploads < MAX_CONCURRENT_UPLOADS) {
      var next = null;
      for (var i = 0; i < state.uploads.length; i += 1) {
        if (state.uploads[i].status === "queued") {
          next = state.uploads[i];
          break;
        }
      }
      if (!next) {
        break;
      }
      if (state.maxUploadBytes > 0 && next.size > state.maxUploadBytes) {
        next.status = "error";
        next.error = "Too large — the limit is " + formatBytes(state.maxUploadBytes) + " per file.";
        toast("“" + next.name + "” — " + next.error, "error");
        renderUploads();
        continue;
      }
      startUpload(next);
    }
  }

  function startUpload(item) {
    item.status = "uploading";
    item.pct = 0;
    item.loaded = 0;
    state.activeUploads += 1;
    renderUploads();

    var xhr = new XMLHttpRequest();
    item.xhr = xhr;
    xhr.open("POST", "/api/upload?name=" + encodeURIComponent(item.name), true);
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.setRequestHeader("Accept", "application/json");
    xhr.upload.onprogress = function (event) {
      if (item.status !== "uploading" || item.xhr !== xhr || !event.lengthComputable || event.total <= 0) {
        return;
      }
      // Hold at 99% until the server confirms the file is safely stored.
      item.pct = Math.min(99, Math.round((event.loaded / event.total) * 100));
      item.loaded = event.loaded;
      paintUploadProgress(item);
    };
    xhr.onload = function () {
      finishUpload(item, xhr);
    };
    xhr.onerror = function () {
      failUpload(item, "Network error — is the computer still running Wi-Fi Drop?");
    };
    xhr.onabort = function () {
      failUpload(item, "Upload cancelled.");
    };
    xhr.ontimeout = function () {
      failUpload(item, "The upload timed out. Please try again.");
    };
    try {
      xhr.send(item.file);
    } catch (err) {
      failUpload(item, "Couldn't start the upload.");
    }
  }

  function finishUpload(item, xhr) {
    if (item.status !== "uploading" || item.xhr !== xhr) {
      return;
    }
    item.xhr = null;

    var data = null;
    try {
      data = JSON.parse(xhr.responseText);
    } catch (err) {
      data = null;
    }

    if (xhr.status === 201) {
      var saved = data && data.file ? data.file : null;
      item.status = "done";
      item.pct = 100;
      item.loaded = item.size;
      item.finalName = saved && typeof saved.name === "string" ? saved.name : item.name;
      item.renamed = Boolean(data && data.renamed);
      releaseUploadSlot(item);
      if (item.renamed) {
        toast("Saved as “" + item.finalName + "” — “" + item.name + "” already existed.", "info");
      } else {
        toast("Uploaded “" + item.finalName + "”", "success");
      }
      scheduleRefresh();
      return;
    }

    if (xhr.status === 401) {
      // showLock (via handleSessionLost) aborts the remaining uploads and
      // resets the upload queue for the next session.
      handleSessionLost("Your session has ended. Scan the QR code again or enter the access token.");
      return;
    }

    var message = data && typeof data.message === "string" && data.message ? data.message : "Upload failed (HTTP " + (xhr.status || "error") + ").";
    failUpload(item, message);
  }

  function failUpload(item, message) {
    if (item.status !== "uploading") {
      return;
    }
    item.status = "error";
    item.error = message;
    item.xhr = null;
    releaseUploadSlot(item);
    toast("“" + item.name + "” — " + message, "error");
  }

  // releaseUploadSlot updates bookkeeping and re-renders, then starts any
  // queued upload that was waiting for a free slot.
  function releaseUploadSlot(item) {
    state.activeUploads = Math.max(0, state.activeUploads - 1);
    renderUploads();
    pumpUploads();
  }

  function abortUploads() {
    var pending = state.uploads.slice();
    state.uploads = [];
    state.activeUploads = 0;
    for (var i = 0; i < pending.length; i += 1) {
      var item = pending[i];
      if (item.xhr) {
        var xhr = item.xhr;
        item.xhr = null;
        item.status = "aborted";
        try {
          xhr.abort();
        } catch (err) {
          // Nothing else to clean up.
        }
      }
    }
    renderUploads();
  }

  function removeUpload(id) {
    for (var i = 0; i < state.uploads.length; i += 1) {
      var item = state.uploads[i];
      if (item.id === id) {
        if (item.xhr) {
          return; // Only finished items can be dismissed.
        }
        state.uploads.splice(i, 1);
        renderUploads();
        return;
      }
    }
  }

  function clearFinishedUploads() {
    state.uploads = state.uploads.filter(function (item) {
      return item.status === "queued" || item.status === "uploading";
    });
    renderUploads();
  }

  function paintUploadProgress(item) {
    var refs = item.refs;
    if (!refs) {
      return;
    }
    var pct = Math.max(0, Math.min(100, item.pct));
    if (refs.fill) {
      refs.fill.style.width = pct + "%";
    }
    if (refs.pct) {
      refs.pct.textContent = pct + "%";
    }
    if (refs.bar) {
      refs.bar.setAttribute("aria-valuenow", String(pct));
    }
    if (refs.detail) {
      refs.detail.textContent = formatBytes(item.loaded) + " of " + formatBytes(item.size);
    }
  }

  function renderUploads() {
    els.uploadList.replaceChildren();
    els.uploadHead.hidden = state.uploads.length === 0;
    els.uploadList.hidden = state.uploads.length === 0;

    var fragment = document.createDocumentFragment();
    for (var i = 0; i < state.uploads.length; i += 1) {
      fragment.appendChild(buildUploadItem(state.uploads[i]));
    }
    els.uploadList.appendChild(fragment);
  }

  function buildUploadItem(item) {
    var row = makeElement("li", "upload-item");
    row.dataset.state = item.status;
    row.dataset.uploadId = String(item.id);

    var top = makeElement("div", "upload-top");
    var name = makeElement("span", "upload-name", item.name);
    name.title = item.name;

    var refs = { fill: null, pct: null, bar: null, detail: null };

    if (item.status === "done" || item.status === "error") {
      var dismiss = makeElement("button", "item-dismiss");
      dismiss.type = "button";
      dismiss.setAttribute("aria-label", "Remove " + item.name + " from the upload list");
      dismiss.innerHTML = ICONS.close;
      dismiss.addEventListener("click", function () {
        removeUpload(item.id);
      });
      top.appendChild(name);
      top.appendChild(dismiss);
    } else {
      refs.pct = makeElement("span", "upload-pct", item.status === "queued" ? "Waiting" : item.pct + "%");
      top.appendChild(name);
      top.appendChild(refs.pct);
    }

    var bar = makeElement("div", "upload-bar");
    bar.setAttribute("role", "progressbar");
    bar.setAttribute("aria-label", "Upload progress for " + item.name);
    bar.setAttribute("aria-valuemin", "0");
    bar.setAttribute("aria-valuemax", "100");
    bar.setAttribute("aria-valuenow", String(item.pct));
    var fill = makeElement("span", "upload-fill");
    fill.style.width = Math.max(0, Math.min(100, item.pct)) + "%";
    bar.appendChild(fill);
    refs.fill = fill;
    refs.bar = bar;

    var bottom = makeElement("div", "upload-bottom");
    var statusText = "";
    var detailText = "";
    if (item.status === "queued") {
      statusText = "Waiting…";
      detailText = formatBytes(item.size);
    } else if (item.status === "uploading") {
      statusText = "Uploading…";
      detailText = formatBytes(item.loaded) + " of " + formatBytes(item.size);
    } else if (item.status === "done") {
      statusText = item.renamed
        ? "Saved as “" + item.finalName + "” — a file with that name already existed"
        : "Saved to the computer";
      detailText = formatBytes(item.size);
    } else {
      statusText = item.error || "Upload failed.";
      detailText = "";
    }
    var statusEl = makeElement("span", "upload-status", statusText);
    var detailEl = makeElement("span", "upload-detail", detailText);
    refs.detail = detailEl;
    bottom.appendChild(statusEl);
    bottom.appendChild(detailEl);

    row.appendChild(top);
    row.appendChild(bar);
    row.appendChild(bottom);

    item.refs = refs;
    return row;
  }

  /* ---------- Toasts ---------- */

  function toast(message, type) {
    type = type || "success";
    var icon = type === "error" ? ICONS.alert : type === "success" ? ICONS.check : ICONS.info;
    var el = makeElement("div", "toast toast--" + type);
    el.setAttribute("role", type === "error" ? "alert" : "status");
    el.innerHTML = icon;
    el.appendChild(makeElement("span", "", message));

    while (els.toasts.children.length >= 3) {
      els.toasts.firstElementChild.remove();
    }
    els.toasts.appendChild(el);

    var lifetime = type === "error" ? 6500 : 4200;
    window.setTimeout(function () {
      el.classList.add("is-leaving");
      window.setTimeout(function () {
        el.remove();
      }, 220);
    }, lifetime);
  }

  /* ---------- Drag and drop ---------- */

  function dragHasFiles(event) {
    var dt = event.dataTransfer;
    if (!dt) {
      return false;
    }
    var types = dt.types;
    if (!types) {
      return false;
    }
    for (var i = 0; i < types.length; i += 1) {
      if (types[i] === "Files") {
        return true;
      }
    }
    return false;
  }

  function bindDragAndDrop() {
    els.dropzone.addEventListener("dragenter", function (event) {
      if (!dragHasFiles(event)) {
        return;
      }
      event.preventDefault();
      dragDepth += 1;
      els.dropzone.classList.add("is-dragging");
    });
    els.dropzone.addEventListener("dragover", function (event) {
      if (!dragHasFiles(event)) {
        return;
      }
      event.preventDefault();
      if (event.dataTransfer) {
        event.dataTransfer.dropEffect = "copy";
      }
    });
    els.dropzone.addEventListener("dragleave", function () {
      dragDepth = Math.max(0, dragDepth - 1);
      if (dragDepth === 0) {
        els.dropzone.classList.remove("is-dragging");
      }
    });
    els.dropzone.addEventListener("drop", function (event) {
      if (!dragHasFiles(event)) {
        return;
      }
      event.preventDefault();
      dragDepth = 0;
      els.dropzone.classList.remove("is-dragging");
      if (event.dataTransfer && event.dataTransfer.files && event.dataTransfer.files.length) {
        queueFiles(event.dataTransfer.files);
      }
    });

    // Stop the browser from navigating away when files are dropped elsewhere.
    window.addEventListener("dragover", function (event) {
      if (dragHasFiles(event)) {
        event.preventDefault();
      }
    });
    window.addEventListener("drop", function (event) {
      if (dragHasFiles(event)) {
        event.preventDefault();
      }
    });
  }

  /* ---------- Event wiring ---------- */

  function bindEvents() {
    els.unlockForm.addEventListener("submit", onUnlockSubmit);
    els.lockBtn.addEventListener("click", onLockClick);

    els.dropzone.addEventListener("click", function (event) {
      if (event.target === els.fileInput) {
        return;
      }
      els.fileInput.click();
    });
    els.fileInput.addEventListener("change", function () {
      if (els.fileInput.files && els.fileInput.files.length) {
        queueFiles(els.fileInput.files);
      }
      els.fileInput.value = "";
    });

    els.refreshBtn.addEventListener("click", function () {
      loadFiles({ manual: true });
    });
    els.clearUploadsBtn.addEventListener("click", clearFinishedUploads);

    bindDragAndDrop();

    window.addEventListener("online", onBrowserOnline);
    window.addEventListener("offline", onBrowserOffline);
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "visible") {
        refreshIfStale();
      }
    });
    window.addEventListener("focus", refreshIfStale);
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", onReady);
  } else {
    onReady();
  }
})();
