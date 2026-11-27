(function () {
  'use strict';

  function getCSRFToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute('content') || '' : '';
  }

  function showToast(msg) {
    var el = document.getElementById('yt-toast');
    if (!el) return;
    el.textContent = msg;
    el.hidden = false;
    clearTimeout(showToast._timer);
    showToast._timer = setTimeout(function () {
      el.hidden = true;
    }, 2400);
  }

  function startSPF() {
    var bar = document.getElementById('spf-progress-bar');
    if (!bar) return;
    bar.classList.remove('is-done');
    bar.classList.add('is-loading');
  }

  function finishSPF() {
    var bar = document.getElementById('spf-progress-bar');
    if (!bar) return;
    bar.classList.remove('is-loading');
    bar.classList.add('is-done');
  }

  function postJSON(url, payload, opts) {
    var headers = {
      'Content-Type': 'application/json',
      'Accept': 'application/json',
      'X-CSRF-Token': getCSRFToken()
    };
    return fetch(url, {
      method: 'POST',
      headers: headers,
      credentials: 'same-origin',
      keepalive: Boolean(opts && opts.keepalive),
      body: JSON.stringify(payload || {})
    }).then(function (resp) {
      return resp.text().then(function (text) {
        var data = null;
        try {
          data = text ? JSON.parse(text) : null;
        } catch (e) {
          data = null;
        }
        return { ok: resp.ok, status: resp.status, data: data };
      });
    });
  }

  function escapeHTML(str) {
    return String(str || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function initSPFNavigation() {
    document.addEventListener('click', function (e) {
      var link = e.target.closest('a[href]');
      if (!link) return;
      if (link.target === '_blank' || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      var href = link.getAttribute('href') || '';
      if (!href || href.charAt(0) === '#') return;
      startSPF();
    });
    window.addEventListener('pageshow', finishSPF);
  }

  function initGuideToggle() {
    var btn = document.getElementById('guide-toggle-btn');
    if (!btn) return;
    btn.addEventListener('click', function () {
      document.body.classList.toggle('guide-open');
    });
  }

  function initAccountDropdown() {
    var btn = document.getElementById('account-btn');
    var dd = document.getElementById('account-dropdown');
    if (!btn || !dd) return;

    btn.addEventListener('click', function (e) {
      e.stopPropagation();
      dd.hidden = !dd.hidden;
    });

    document.addEventListener('click', function (e) {
      if (!dd.hidden && !dd.contains(e.target) && !btn.contains(e.target)) {
        dd.hidden = true;
      }
    });

    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && !dd.hidden) {
        dd.hidden = true;
      }
    });
  }

  function initCarousels() {
    document.addEventListener('click', function (e) {
      var btn = e.target.closest('.shelf-nav-btn');
      if (!btn) return;
      var wrap = btn.closest('.shelf-carousel-wrap');
      if (!wrap) return;
      var track = wrap.querySelector('.shelf-track');
      if (!track) return;
      var dir = btn.classList.contains('shelf-nav-prev') ? -1 : 1;
      track.scrollBy({ left: dir * 540, behavior: 'smooth' });
    });
  }

  function initLandingYearSelect() {
    var sel = document.getElementById('landing-year-select');
    if (!sel) return;

    var initialYear = sel.value;
    var reqID = 0;

    function buildYearURL(year) {
      var url = new URL(window.location.href);
      url.searchParams.set('year', year);
      return url.pathname + url.search;
    }

    function hasYearOption(year) {
      for (var i = 0; i < sel.options.length; i++) {
        if (sel.options[i].value === year) return true;
      }
      return false;
    }

    function loadYear(year, pushHistory) {
      var targetURL = buildYearURL(year);
      var thisReq = ++reqID;
      startSPF();

      fetch(targetURL, {
        credentials: 'same-origin',
        headers: { 'Accept': 'text/html' }
      }).then(function (resp) {
        if (!resp.ok) throw new Error('HTTP ' + resp.status);
        return resp.text();
      }).then(function (html) {
        if (thisReq !== reqID) return;
        var doc = new DOMParser().parseFromString(html, 'text/html');
        var nextEl = doc.getElementById('landing-trending-shelves');
        var currentEl = document.getElementById('landing-trending-shelves');
        if (!nextEl || !currentEl) {
          window.location.href = targetURL;
          return;
        }
        currentEl.innerHTML = nextEl.innerHTML;
        if (doc.title) document.title = doc.title;
        if (pushHistory && window.history && window.history.pushState) {
          window.history.pushState({ year: year }, '', targetURL);
        }
        finishSPF();
      }).catch(function () {
        if (thisReq !== reqID) return;
        window.location.href = targetURL;
      });
    }

    sel.addEventListener('change', function () {
      loadYear(sel.value, true);
    });

    window.addEventListener('popstate', function () {
      var year = new URLSearchParams(window.location.search).get('year') || initialYear;
      if (!hasYearOption(year)) return;
      sel.value = year;
      loadYear(year, false);
    });
  }

  function initSubsYearSelect() {
    var sel = document.getElementById('subs-year-select');
    if (!sel) return;
    sel.addEventListener('change', function () {
      var year = parseInt(sel.value, 10);
      if (!year) return;
      startSPF();
      postJSON('/api/preferences/year', { year: year }).then(function (res) {
        if (!res.ok) {
          finishSPF();
          showToast((res.data && res.data.error) || 'Could not update year');
          return;
        }
        window.location.reload();
      }).catch(function () {
        finishSPF();
        showToast('Could not update year');
      });
    });
  }

  function initWatchActions() {
    document.addEventListener('click', function (e) {
      var wlBtn = e.target.closest('.js-wl-btn');
      if (wlBtn) {
        e.preventDefault();
        e.stopPropagation();
        var videoID = wlBtn.getAttribute('data-video-id');
        if (!videoID) return;
        postJSON('/api/watch-later', { video_id: videoID }).then(function (res) {
          if (!res.ok || !res.data) {
            showToast('Could not update Watch Later');
            return;
          }
          var inQueue = Boolean(res.data.in_watch_later);
          document.querySelectorAll('.js-wl-btn').forEach(function (btn) {
            if (btn.getAttribute('data-video-id') !== videoID) return;
            btn.classList.toggle('is-queued', inQueue);
            btn.setAttribute('aria-pressed', inQueue ? 'true' : 'false');
            if (btn.hasAttribute('data-label-mode')) {
              btn.textContent = inQueue ? 'In Watch Later' : 'Watch Later';
            } else {
              btn.innerHTML = inQueue ? '&#10003;' : '&#128339;';
            }
          });
          var badge = document.getElementById('guide-wl-count');
          if (badge && typeof res.data.count === 'number') {
            badge.textContent = res.data.count > 0 ? String(res.data.count) : '';
          }
          showToast(inQueue ? 'Added to Watch Later' : 'Removed from Watch Later');
        });
        return;
      }

      var watchBtn = e.target.closest('.js-watch-btn');
      if (watchBtn) {
        e.preventDefault();
        var vid = watchBtn.getAttribute('data-video-id');
        var nextWatched = watchBtn.getAttribute('data-watched') !== 'true';
        postJSON('/api/watch-state', { video_id: vid, watched: nextWatched, hidden: false }).then(function (res) {
          if (!res.ok) {
            showToast('Could not update watch state');
            return;
          }
          watchBtn.setAttribute('data-watched', nextWatched ? 'true' : 'false');
          watchBtn.textContent = nextWatched ? 'Mark unwatched' : 'Mark watched';
          var item = watchBtn.closest('.sub-feed-item, .subs-grid-card');
          if (item) {
            item.classList.toggle('is-watched', nextWatched);
            syncWatchedBadge(item, nextWatched);
          }
        });
        return;
      }

      var hideBtn = e.target.closest('.js-hide-btn');
      if (hideBtn) {
        e.preventDefault();
        var hideID = hideBtn.getAttribute('data-video-id');
        postJSON('/api/watch-state', { video_id: hideID, watched: false, hidden: true }).then(function (res) {
          if (!res.ok) {
            showToast('Could not hide video');
            return;
          }
          var item = hideBtn.closest('.sub-feed-item, .subs-grid-card');
          if (item) item.remove();
          showToast('Video hidden');
        });
        return;
      }

      var vidLink = e.target.closest('.js-video-link');
      if (vidLink) {
        var clickedID = vidLink.getAttribute('data-video-id');
        if (!clickedID || !getCSRFToken()) return;
        postJSON('/api/watch-state', { video_id: clickedID, watched: true, hidden: false }, { keepalive: true }).then(function (res) {
          if (!res.ok) return;
          var item = vidLink.closest('.sub-feed-item, .subs-grid-card');
          if (item) {
            item.classList.add('is-watched');
            syncWatchedBadge(item, true);
            var wb = item.querySelector('.js-watch-btn');
            if (wb) {
              wb.setAttribute('data-watched', 'true');
              wb.textContent = 'Mark unwatched';
            }
          }
        });
      }
    });
  }

  function syncWatchedBadge(item, watched) {
    var wrap = item.querySelector('.yt-thumb-wrap');
    if (!wrap) return;
    var overlay = wrap.querySelector('.yt-watched-overlay');
    if (watched && !overlay) {
      overlay = document.createElement('span');
      overlay.className = 'yt-watched-overlay';
      overlay.innerHTML = '<span class="yt-watched-tag">Watched</span>';
      wrap.appendChild(overlay);
    } else if (!watched && overlay) {
      overlay.remove();
    }
  }

  function initCopyRSS() {
    function copyFromInput(inputID) {
      var input = document.getElementById(inputID);
      if (!input) return;
      var val = input.value;
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(val).then(function () {
          showToast('Private RSS URL copied');
        }).catch(function () {
          fallbackCopy(input);
        });
      } else {
        fallbackCopy(input);
      }
    }

    function fallbackCopy(input) {
      input.select();
      try {
        document.execCommand('copy');
        showToast('Private RSS URL copied');
      } catch (e) {
        showToast('Select and copy the RSS URL');
      }
    }

    var sideBtn = document.getElementById('side-copy-rss-btn');
    if (sideBtn) {
      sideBtn.addEventListener('click', function () {
        copyFromInput('side-rss-input');
      });
    }
    var ddBtn = document.getElementById('dd-copy-rss-btn');
    if (ddBtn) {
      ddBtn.addEventListener('click', function () {
        copyFromInput('side-rss-input');
      });
    }
    var settingsBtn = document.getElementById('settings-copy-rss-btn');
    if (settingsBtn) {
      settingsBtn.addEventListener('click', function () {
        copyFromInput('settings-rss-input');
      });
    }
  }

  function initRotateRSS() {
    var btn = document.getElementById('settings-rotate-rss-btn');
    if (!btn) return;
    btn.addEventListener('click', function (e) {
      e.preventDefault();
      btn.disabled = true;
      postJSON('/settings/rss/rotate', {}, {}).then(function (res) {
        btn.disabled = false;
        if (!res.ok || !res.data || !res.data.rss_url) {
          showToast((res.data && res.data.error) || 'Could not rotate private RSS URL');
          return;
        }
        ['settings-rss-input', 'dd-rss-input', 'side-rss-input'].forEach(function (id) {
          var input = document.getElementById(id);
          if (input) input.value = res.data.rss_url;
        });
        showToast('Private RSS URL rotated');
      }).catch(function () {
        btn.disabled = false;
        showToast('Could not rotate private RSS URL');
      });
    });
  }

  function initSubscribeAndSwap() {
    var swapBackdrop = document.getElementById('swap-modal-backdrop');

    function closeSwapModal() {
      if (swapBackdrop) {
        swapBackdrop.hidden = true;
        swapBackdrop.innerHTML = '';
      }
    }

    function openSwapModal(addChannelID, addTitle, current, cap, triggerBtn) {
      if (!swapBackdrop) return;
      fetch('/api/subscriptions/status', { credentials: 'same-origin' })
        .then(function (r) { return r.json(); })
        .then(function (statusRes) {
          var channels = (statusRes && statusRes.channels) || [];
          var options = channels.map(function (c) {
            return '<option value="' + escapeHTML(c.id) + '">' + escapeHTML(c.title || c.id) + '</option>';
          }).join('');
          swapBackdrop.innerHTML =
            '<div class="vt-modal vt-modal-sm" role="dialog" aria-modal="true" aria-label="Swap channel">' +
              '<div class="vt-modal-head"><h2>Channel limit reached (' + escapeHTML(current) + ' / ' + escapeHTML(cap) + ')</h2>' +
              '<button type="button" class="yt-btn yt-btn-default yt-btn-sm js-close-swap">&times;</button></div>' +
              '<div class="vt-modal-body">' +
                '<p style="margin-top:0;">Pick a subscribed channel to replace with <strong>' + escapeHTML(addTitle || addChannelID) + '</strong>, or upgrade to Pro for up to 500 channels.</p>' +
                '<div class="vt-form-row"><label class="vt-form-label" for="swap-remove-select">Replace channel</label>' +
                '<select id="swap-remove-select" class="vt-form-control">' + options + '</select></div>' +
                '<div id="swap-modal-error" class="vt-notice vt-notice-warn" hidden></div>' +
              '</div>' +
              '<div class="vt-modal-foot">' +
                '<a href="/settings" class="yt-btn yt-btn-default">Manage in Settings</a>' +
                '<button type="button" class="yt-btn yt-btn-default js-close-swap">Cancel</button>' +
                '<button type="button" class="yt-btn yt-btn-primary" id="confirm-swap-btn">Swap &amp; Subscribe</button>' +
              '</div>' +
            '</div>';
          swapBackdrop.hidden = false;

          swapBackdrop.querySelectorAll('.js-close-swap').forEach(function (el) {
            el.addEventListener('click', closeSwapModal);
          });
          var confirmBtn = document.getElementById('confirm-swap-btn');
          if (confirmBtn) {
            confirmBtn.addEventListener('click', function () {
              var sel = document.getElementById('swap-remove-select');
              var removeID = sel ? sel.value : '';
              postJSON('/subscriptions/subscribe', {
                channel_id: addChannelID,
                title: addTitle,
                swap_channel_id: removeID
              }).then(function (res) {
                if (!res.ok) {
                  var errEl = document.getElementById('swap-modal-error');
                  if (errEl) {
                    errEl.textContent = (res.data && res.data.error) || 'Swap failed';
                    errEl.hidden = false;
                  }
                  return;
                }
                closeSwapModal();
                markSubscribedButton(triggerBtn);
                showToast('Subscribed');
              });
            });
          }
        });
    }

    function markSubscribedButton(btn) {
      if (!btn) return;
      btn.classList.add('is-subscribed');
      btn.disabled = true;
      btn.textContent = 'Subscribed';
    }

    document.addEventListener('click', function (e) {
      var btn = e.target.closest('.js-subscribe-btn');
      if (!btn) return;
      e.preventDefault();
      var cid = btn.getAttribute('data-channel-id');
      var title = btn.getAttribute('data-channel-title') || '';
      if (!cid) return;
      btn.disabled = true;
      postJSON('/subscriptions/subscribe', { channel_id: cid, title: title }).then(function (res) {
        if (res.ok) {
          markSubscribedButton(btn);
          showToast('Subscribed');
          return;
        }
        btn.disabled = false;
        if (res.status === 409 && res.data && res.data.code === 'channel_cap_reached') {
          openSwapModal(cid, title, res.data.current, res.data.cap, btn);
          return;
        }
        showToast((res.data && res.data.error) || 'Could not subscribe');
      }).catch(function () {
        btn.disabled = false;
        showToast('Could not subscribe');
      });
    });
  }

  function initCSVModal() {
    var backdrop = document.getElementById('csv-modal-backdrop');
    if (!backdrop) return;

    function closeModal() {
      backdrop.hidden = true;
      backdrop.innerHTML = '';
    }

    function openModal() {
      backdrop.innerHTML =
        '<div class="vt-modal" role="dialog" aria-modal="true" aria-label="Import subscriptions.csv">' +
          '<div class="vt-modal-head">' +
            '<h2>Import Google Takeout subscriptions.csv</h2>' +
            '<button type="button" class="yt-btn yt-btn-default yt-btn-sm js-close-csv">&times;</button>' +
          '</div>' +
          '<div class="vt-modal-body">' +
            '<p style="margin-top:0;">Upload your <code>subscriptions.csv</code> file to preview channel activity by year before subscribing.</p>' +
            '<div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-bottom:10px;">' +
              '<input type="file" id="csv-file-input" accept=".csv,text/csv" />' +
              '<button type="button" class="yt-btn yt-btn-primary yt-btn-sm" id="csv-preview-btn">Preview CSV</button>' +
            '</div>' +
            '<div id="csv-preview-error" class="vt-notice vt-notice-warn" hidden></div>' +
            '<div id="csv-preview-results"></div>' +
          '</div>' +
          '<div class="vt-modal-foot">' +
            '<button type="button" class="yt-btn yt-btn-default js-close-csv">Close</button>' +
            '<button type="button" class="yt-btn yt-btn-primary" id="csv-confirm-btn" hidden>Import Selected</button>' +
          '</div>' +
        '</div>';
      backdrop.hidden = false;

      backdrop.querySelectorAll('.js-close-csv').forEach(function (btn) {
        btn.addEventListener('click', closeModal);
      });

      var previewBtn = document.getElementById('csv-preview-btn');
      var confirmBtn = document.getElementById('csv-confirm-btn');
      var latestPreview = null;

      if (previewBtn) {
        previewBtn.addEventListener('click', function () {
          var fileInput = document.getElementById('csv-file-input');
          var errBox = document.getElementById('csv-preview-error');
          var resBox = document.getElementById('csv-preview-results');
          if (!fileInput || !fileInput.files || !fileInput.files[0]) {
            if (errBox) {
              errBox.textContent = 'Choose a subscriptions.csv file first.';
              errBox.hidden = false;
            }
            return;
          }
          if (errBox) errBox.hidden = true;

          var fd = new FormData();
          fd.append('csrf_token', getCSRFToken());
          fd.append('file', fileInput.files[0]);

          previewBtn.disabled = true;
          fetch('/subscriptions/import/preview', {
            method: 'POST',
            headers: { 'X-CSRF-Token': getCSRFToken(), 'Accept': 'application/json' },
            credentials: 'same-origin',
            body: fd
          }).then(function (r) {
            return r.json().then(function (data) { return { ok: r.ok, data: data }; });
          }).then(function (res) {
            previewBtn.disabled = false;
            if (!res.ok) {
              if (errBox) {
                errBox.textContent = (res.data && res.data.error) || 'Failed to parse CSV.';
                errBox.hidden = false;
              }
              return;
            }
            latestPreview = res.data;
            renderCSVPreview(resBox, latestPreview);
            if (confirmBtn) confirmBtn.hidden = false;
          }).catch(function () {
            previewBtn.disabled = false;
            if (errBox) {
              errBox.textContent = 'Upload failed.';
              errBox.hidden = false;
            }
          });
        });
      }

      if (confirmBtn) {
        confirmBtn.addEventListener('click', function () {
          var errBox = document.getElementById('csv-preview-error');
          var checked = Array.prototype.slice.call(
            backdrop.querySelectorAll('.js-csv-ch-check:checked')
          ).map(function (cb) { return cb.value; });
          if (checked.length === 0) {
            if (errBox) {
              errBox.textContent = 'Select at least one channel.';
              errBox.hidden = false;
            }
            return;
          }
          confirmBtn.disabled = true;
          postJSON('/subscriptions/import/confirm', { channel_ids: checked }).then(function (res) {
            confirmBtn.disabled = false;
            if (!res.ok) {
              if (errBox) {
                errBox.textContent = (res.data && res.data.error) || 'Import failed.';
                errBox.hidden = false;
              }
              return;
            }
            closeModal();
            startSPF();
            window.location.reload();
          }).catch(function () {
            confirmBtn.disabled = false;
            if (errBox) {
              errBox.textContent = 'Import failed.';
              errBox.hidden = false;
            }
          });
        });
      }
    }

    function renderCSVPreview(container, data) {
      if (!container || !data) return;
      var maxWeekly = 1;
      (data.year_stats || []).forEach(function (st) {
        if (st.weekly_uploads > maxWeekly) maxWeekly = st.weekly_uploads;
      });
      var bars = (data.year_stats || []).map(function (st) {
        var pct = Math.round((st.weekly_uploads / maxWeekly) * 100);
        var cls = st.year === data.selected_year ? 'csv-bar-fill is-highlight' : 'csv-bar-fill';
        return '<div class="csv-bar-row">' +
          '<strong>' + escapeHTML(st.year) + '</strong>' +
          '<div class="csv-bar-track"><div class="' + cls + '" style="width:' + pct + '%"></div></div>' +
          '<span>' + escapeHTML(st.active_channels) + ' ch &middot; ' + escapeHTML(st.weekly_uploads) + '/wk</span>' +
        '</div>';
      }).join('');

      var rows = (data.channels || []).map(function (ch) {
        var checkedAttr = ch.selected ? ' checked' : '';
        var meta = ch.cached ? (ch.selected_year_count + ' in ' + data.selected_year) : 'Queued on import';
        return '<div class="vt-csv-row">' +
          '<label><input type="checkbox" class="js-csv-ch-check" value="' + escapeHTML(ch.channel_id) + '"' + checkedAttr + '> ' +
          '<span>' + escapeHTML(ch.title || ch.channel_id) + '</span></label>' +
          '<span class="yt-meta-line">' + escapeHTML(meta) + '</span>' +
        '</div>';
      }).join('');

      var capNote = data.cap > 0 ? ('Up to ' + data.cap + ' channels on your plan.') : 'Unlimited channels.';
      container.innerHTML =
        '<div class="yt-meta-line" style="margin-bottom:6px;">Parsed ' + escapeHTML(data.total_parsed) + ' channels. ' + escapeHTML(capNote) + '</div>' +
        '<div class="csv-year-bars">' + bars + '</div>' +
        '<div class="vt-csv-list">' + rows + '</div>';
    }

    ['toolbar-import-csv-btn', 'guide-import-csv-btn', 'dd-open-csv-btn'].forEach(function (id) {
      var el = document.getElementById(id);
      if (el) el.addEventListener('click', openModal);
    });
    document.querySelectorAll('.js-open-csv').forEach(function (el) {
      el.addEventListener('click', openModal);
    });
  }

  function initDigestPreviewModal() {
    var backdrop = document.getElementById('email-modal-backdrop');
    if (!backdrop) return;

    function closeModal() {
      backdrop.hidden = true;
      backdrop.innerHTML = '';
    }

    function setSampleStatus(msg, isError) {
      var box = document.getElementById('digest-sample-status');
      if (!box) return;
      box.textContent = msg;
      box.className = isError ? 'vt-notice vt-notice-warn' : 'vt-notice';
      box.hidden = !msg;
    }

    function bindModalEvents() {
      backdrop.querySelectorAll('.js-close-email').forEach(function (btn) {
        btn.addEventListener('click', closeModal);
      });

      var sendBtn = document.getElementById('digest-send-sample-btn');
      if (sendBtn) {
        sendBtn.addEventListener('click', function () {
          sendBtn.disabled = true;
          setSampleStatus('', false);
          postJSON('/digest/sample', {}).then(function (res) {
            sendBtn.disabled = false;
            if (!res.ok) {
              var errMsg = (res.data && res.data.error) || 'Could not send sample digest.';
              setSampleStatus(errMsg, true);
              showToast(errMsg);
              return;
            }
            var count = res.data && typeof res.data.video_count === 'number' ? res.data.video_count : 0;
            var okMsg = count > 0 ? ('Sample digest sent (' + count + ' videos).') : 'Sample digest sent.';
            setSampleStatus(okMsg, false);
            showToast('Sample digest sent');
          }).catch(function () {
            sendBtn.disabled = false;
            setSampleStatus('Failed to send sample digest.', true);
            showToast('Failed to send sample digest');
          });
        });
      }
    }

    function openModal() {
      var dd = document.getElementById('account-dropdown');
      if (dd && !dd.hidden) {
        dd.hidden = true;
      }

      backdrop.innerHTML =
        '<div class="vt-modal" role="dialog" aria-modal="true" aria-label="Daily digest preview">' +
          '<div class="vt-modal-head"><h2>Daily Email Digest Preview</h2>' +
          '<button type="button" class="yt-btn yt-btn-default yt-btn-sm js-close-email" aria-label="Close">&times;</button></div>' +
          '<div class="vt-modal-body"><p class="yt-meta-line" style="margin:0;">Loading 2013 digest preview...</p></div>' +
          '<div class="vt-modal-foot"><button type="button" class="yt-btn yt-btn-default js-close-email">Close</button></div>' +
        '</div>';
      backdrop.hidden = false;
      bindModalEvents();

      fetch('/digest/preview?modal=1', {
        credentials: 'same-origin',
        headers: { 'Accept': 'text/html' }
      }).then(function (resp) {
        if (!resp.ok) {
          throw new Error('Failed to load preview');
        }
        return resp.text();
      }).then(function (html) {
        if (backdrop.hidden) return;
        backdrop.innerHTML = html;
        bindModalEvents();
      }).catch(function () {
        if (backdrop.hidden) return;
        var body = backdrop.querySelector('.vt-modal-body');
        if (body) {
          body.innerHTML = '<div class="vt-notice vt-notice-warn">Could not load digest preview.</div>';
        }
      });
    }

    backdrop.addEventListener('click', function (e) {
      if (e.target === backdrop) {
        closeModal();
      }
    });

    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && !backdrop.hidden) {
        closeModal();
      }
    });

    ['side-preview-email-btn', 'guide-email-digest-btn', 'dd-open-email-btn'].forEach(function (id) {
      var el = document.getElementById(id);
      if (el) el.addEventListener('click', openModal);
    });
  }

  function initStatusPolling() {
    var pill = document.getElementById('subs-indexing-pill');
    if (!pill || pill.getAttribute('data-needs-poll') !== 'true') return;

    var timer = setInterval(function () {
      fetch('/api/subscriptions/status', { credentials: 'same-origin' })
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (res) {
          if (!res || !res.status) return;
          if (res.status.summary) {
            pill.textContent = res.status.summary;
          }
          if (res.status.indexing === 0 && res.status.pending === 0) {
            clearInterval(timer);
            pill.hidden = true;
          }
        })
        .catch(function () {});
    }, 5000);
  }

  function initUnsubscribeButtons() {
    document.addEventListener('click', function (e) {
      var btn = e.target.closest('.js-unsub-btn');
      if (!btn) return;
      e.preventDefault();
      var cid = btn.getAttribute('data-channel-id');
      if (!cid) return;
      btn.disabled = true;
      postJSON('/subscriptions/unsubscribe', { channel_id: cid }).then(function (res) {
        if (!res.ok) {
          btn.disabled = false;
          showToast((res.data && res.data.error) || 'Could not unsubscribe');
          return;
        }
        var row = btn.closest('.vt-sub-row');
        if (row) row.remove();
        showToast('Unsubscribed');
      }).catch(function () {
        btn.disabled = false;
        showToast('Could not unsubscribe');
      });
    });
  }

  function initSettingsReplayDate() {
    var radios = document.querySelectorAll('input[name="replay_date_mode"]');
    var box = document.getElementById('settings-custom-date-fields');
    var monthSel = document.getElementById('settings-start-month');
    var daySel = document.getElementById('settings-start-day');
    var yearSel = document.getElementById('settings-year');
    if (!radios.length || !box || !monthSel || !daySel) return;

    function daysInMonth(year, month) {
      return new Date(Date.UTC(year, month, 0)).getUTCDate();
    }

    function syncDayOptions() {
      var year = parseInt((yearSel && yearSel.value) || '2013', 10) || 2013;
      var month = parseInt(monthSel.value, 10) || 1;
      var maxDays = daysInMonth(year, month);
      var currentDay = parseInt(daySel.value, 10) || 1;
      var clampedDay = currentDay > maxDays ? maxDays : currentDay;
      for (var i = 0; i < daySel.options.length; i++) {
        var optDay = parseInt(daySel.options[i].value, 10);
        var invalid = optDay > maxDays;
        daySel.options[i].disabled = invalid;
        daySel.options[i].hidden = invalid;
      }
      if (currentDay > maxDays) {
        daySel.value = String(clampedDay);
      }
    }

    function syncMode() {
      var isCustom = false;
      radios.forEach(function (r) {
        if (r.checked && r.value === 'custom') isCustom = true;
      });
      box.classList.toggle('is-disabled', !isCustom);
      monthSel.disabled = !isCustom;
      daySel.disabled = !isCustom;
    }

    radios.forEach(function (r) {
      r.addEventListener('change', syncMode);
    });
    monthSel.addEventListener('change', syncDayOptions);
    if (yearSel) yearSel.addEventListener('change', syncDayOptions);

    syncDayOptions();
    syncMode();
  }

  document.addEventListener('DOMContentLoaded', function () {
    initSPFNavigation();
    initGuideToggle();
    initAccountDropdown();
    initCarousels();
    initLandingYearSelect();
    initSubsYearSelect();
    initSettingsReplayDate();
    initWatchActions();
    initCopyRSS();
    initRotateRSS();
    initSubscribeAndSwap();
    initUnsubscribeButtons();
    initCSVModal();
    initDigestPreviewModal();
    initStatusPolling();
  });
})();
