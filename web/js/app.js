(() => {
  function showMessage(text, isError) {
    var main = document.querySelector('main');
    var el = main.querySelector('.flash');
    if (!el) {
      el = document.createElement('p');
      el.className = 'flash';
      main.prepend(el);
    }
    el.textContent = text;
    el.classList.toggle('flash-error', Boolean(isError));
    el.scrollIntoView({ block: 'nearest' });
  }

  async function submitForm(form, submitter) {
    var button = submitter || form.querySelector('button[type="submit"]');
    if (button) button.disabled = true;
    var action = form.getAttribute('action') || window.location.href;
    if (submitter && submitter.hasAttribute('formaction')) {
      action = submitter.getAttribute('formaction');
    }
    var data = new FormData(form);
    if (submitter && submitter.name) {
      data.append(submitter.name, submitter.value);
    }
    try {
      var response = await fetch(action, {
        method: 'POST',
        body: data,
        headers: { 'X-Requested-With': 'fetch' }
      });
      if (!response.ok) {
        var errorText = (await response.text()).trim();
        showMessage(errorText || ('Request failed (' + response.status + ')'), true);
        return;
      }
      var finalUrl = new URL(response.url, window.location.href);
      var cleanUrl = new URL(finalUrl.href);
      cleanUrl.searchParams.delete('msg');
      if (finalUrl.pathname !== window.location.pathname) {
        window.location.assign(cleanUrl.href);
        return;
      }
      var html = await response.text();
      var doc = new DOMParser().parseFromString(html, 'text/html');
      var newMain = doc.querySelector('main');
      if (newMain) document.querySelector('main').replaceWith(newMain);
      var newStatus = doc.querySelector('.status');
      var status = document.querySelector('.status');
      if (newStatus && status) status.replaceWith(newStatus);
      document.title = doc.title;
      window.history.replaceState(null, '', cleanUrl.pathname + cleanUrl.search);
    } catch (err) {
      showMessage('Request failed: ' + err.message, true);
    } finally {
      if (button) button.disabled = false;
    }
  }

  document.addEventListener('submit', (event) => {
    var form = event.target;
    if (!(form instanceof HTMLFormElement) || (form.getAttribute('method') || 'get').toLowerCase() !== 'post') {
      return;
    }
    event.preventDefault();
    submitForm(form, event.submitter);
  });

  function indentFilterCode(textarea, outdent) {
    var value = textarea.value;
    var start = textarea.selectionStart;
    var end = textarea.selectionEnd;
    if (!outdent && start === end) {
      textarea.setRangeText('\t', start, end, 'end');
      textarea.dispatchEvent(new Event('input', { bubbles: true }));
      return;
    }
    var lineStart = value.lastIndexOf('\n', start - 1) + 1;
    var effectiveEnd = end;
    if (end > start && value.charAt(end - 1) === '\n') effectiveEnd = end - 1;
    var lineEnd = value.indexOf('\n', effectiveEnd);
    if (lineEnd === -1) lineEnd = value.length;
    var block = value.slice(lineStart, lineEnd);
    var lines = block.split('\n');
    var changed = false;
    var firstLineRemoved = 0;
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      if (outdent) {
        var remove = 0;
        if (line.charAt(0) === '\t') remove = 1;
        else if (line.slice(0, 2) === '  ') remove = 2;
        else if (line.charAt(0) === ' ') remove = 1;
        if (remove > 0) {
          lines[i] = line.slice(remove);
          if (i === 0) firstLineRemoved = remove;
          changed = true;
        }
      } else {
        lines[i] = '\t' + line;
        changed = true;
      }
    }
    if (!changed) return;
    var replacement = lines.join('\n');
    textarea.setRangeText(replacement, lineStart, lineEnd, 'select');
    if (start === end) {
      var offset = outdent ? Math.max(0, start - lineStart - firstLineRemoved) : start - lineStart + 1;
      var caret = lineStart + offset;
      textarea.setSelectionRange(caret, caret);
    } else {
      textarea.setSelectionRange(lineStart, lineStart + replacement.length);
    }
    textarea.dispatchEvent(new Event('input', { bubbles: true }));
  }

  document.addEventListener('keydown', (event) => {
    if (event.key !== 'Tab') return;
    var textarea = event.target;
    if (!(textarea instanceof HTMLTextAreaElement) || textarea.id !== 'filter-code') return;
    event.preventDefault();
    indentFilterCode(textarea, event.shiftKey);
  });

  function resetUrlEditor(row) {
    var view = row.querySelector('.url-view');
    var editor = row.querySelector('.url-editor');
    if (!view || !editor || editor.hidden) return;
    var input = editor.querySelector('input[name="new_url"]');
    input.value = view.dataset.url;
    input.disabled = true;
    editor.hidden = true;
    view.hidden = false;
  }

  document.addEventListener('click', (event) => {
    var editBtn = event.target.closest('.url-edit-btn');
    var editRow = editBtn ? editBtn.closest('.row-form') : null;
    document.querySelectorAll('.row-form').forEach((row) => {
      var editor = row.querySelector('.url-editor');
      if (!editor || editor.hidden) return;
      if (row === editRow) return;
      if (editor.contains(event.target)) return;
      resetUrlEditor(row);
    });
    if (!editBtn || !editRow) return;
    var view = editRow.querySelector('.url-view');
    var editor = editRow.querySelector('.url-editor');
    var input = editor.querySelector('input[name="new_url"]');
    if (!view || !editor || !input) return;
    view.hidden = true;
    editor.hidden = false;
    input.disabled = false;
    input.value = view.dataset.url;
    input.focus();
    input.select();
  });

  document.addEventListener('change', (event) => {
    if (event.target && event.target.id === 'select-all') {
      var checked = event.target.checked;
      document.querySelectorAll('input[name="urls"][form="bulk-form"]').forEach((box) => {
        box.checked = checked;
      });
    }
    if (event.target instanceof HTMLSelectElement && event.target.name === 'script' && event.target.value === '__new_filter__') {
      window.location.href = '/filters/new';
    }
  });

  function formatAgo(unix) {
    var seconds = Math.max(0, Math.floor(Date.now() / 1000) - unix);
    if (seconds < 60) return seconds === 1 ? '1 second ago' : seconds + ' seconds ago';
    var minutes = Math.floor(seconds / 60);
    if (minutes < 60) return minutes === 1 ? '1 minute ago' : minutes + ' minutes ago';
    var hours = Math.floor(minutes / 60);
    if (hours < 24) return hours === 1 ? '1 hour ago' : hours + ' hours ago';
    var days = Math.floor(hours / 24);
    return days === 1 ? '1 day ago' : days + ' days ago';
  }

  function applyStatus(el, updating, paused, checked, error) {
    el.dataset.updating = updating ? 'true' : 'false';
    el.dataset.paused = paused ? 'true' : 'false';
    el.dataset.checked = String(checked || 0);
    el.dataset.error = error || '';
    var kind = 'updated';
    var text = 'updated ' + formatAgo(checked);
    if (updating) {
      kind = 'updating';
      text = 'updating...';
    } else if (paused) {
      kind = 'paused';
      text = 'paused';
    } else if (error) {
      kind = 'error';
      text = 'error: ' + error;
    } else if (!checked) {
      kind = 'new';
      text = 'new';
    }
    el.className = 'page-status status-' + kind;
    el.textContent = text;
    el.title = (!updating && !paused && error) ? error : '';
  }

  function refreshRelativeTimes() {
    document.querySelectorAll('.page-status').forEach((el) => {
      if (el.dataset.updating === 'true' || el.dataset.paused === 'true') return;
      var checked = parseInt(el.dataset.checked || '0', 10);
      applyStatus(el, false, false, checked, el.dataset.error || '');
    });
  }

  async function pollStatuses() {
    if (!document.querySelector('.page-status')) return;
    try {
      var response = await fetch('/pages/status', {
        cache: 'no-store',
        headers: { 'X-Requested-With': 'fetch' }
      });
      if (!response.ok) return;
      var statuses = await response.json();
      document.querySelectorAll('.page-status').forEach((el) => {
        var status = statuses[el.dataset.url];
        if (!status) return;
        applyStatus(el, Boolean(status.updating), Boolean(status.paused), Number(status.checked) || 0, status.error || '');
      });
    } catch (err) {
    }
  }

  setInterval(refreshRelativeTimes, 1000);
  setInterval(pollStatuses, 3000);
})();
