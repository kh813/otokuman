(() => {
  'use strict';

  const state = {
    meta: null,
    categories: [],
    updateStatus: null,
    wakeLock: null,
    filters: {
      q: '',
      status: 'active',
      category: '',
      expiring_within: '',
      sort: 'expires'
    }
  };

  // --- Utilities ---

  function esc(str) {
    if (str === null || str === undefined) return '';
    return String(str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function fmtNum(n) {
    return Number(n || 0).toLocaleString('ja-JP');
  }

  function todayDateStr() {
    const d = new Date();
    const y = d.getFullYear();
    const m = String(d.getMonth() + 1).padStart(2, '0');
    const day = String(d.getDate()).padStart(2, '0');
    return `${y}-${m}-${day}`;
  }

  function voucherBadgeHtml(v) {
    if (v.status === 'closed') {
      if (v.close_reason === 'abandoned') {
        return `<span class="badge badge-abandoned">${esc(v.status_label || '放棄')}</span>`;
      }
      return `<span class="badge badge-done">✓ ${esc(v.status_label || '利用完了')}</span>`;
    }
    return `<span class="badge badge-${esc(v.status)}">${esc(v.status_label)}</span>`;
  }

  function showToast(msg) {
    const el = document.getElementById('toast');
    if (!el) return;
    el.textContent = msg;
    el.classList.remove('hidden');
    clearTimeout(el._timer);
    el._timer = setTimeout(() => el.classList.add('hidden'), 3200);
  }

  async function apiFetch(path, options = {}) {
    const headers = Object.assign({}, options.headers || {});
    const method = (options.method || 'GET').toUpperCase();
    if (method !== 'GET' && method !== 'HEAD') {
      headers['X-Requested-With'] = 'otokuman';
      if (!(options.body instanceof FormData) && !headers['Content-Type']) {
        headers['Content-Type'] = 'application/json';
      }
    }
    const resp = await fetch(path, Object.assign({}, options, { headers, cache: 'no-store' }));
    let data = {};
    try {
      data = await resp.json();
    } catch (_) {
      data = {};
    }
    if (!resp.ok) {
      throw new Error(data.error || `エラーが発生しました (HTTP ${resp.status})`);
    }
    return data;
  }

  function isMobileCameraDevice() {
    const ua = navigator.userAgent || '';
    if (/iPhone|iPad|iPod|Android/i.test(ua)) return true;
    // iPadOS Safari reports MacIntel with multi-touch support
    if (navigator.platform === 'MacIntel' && (navigator.maxTouchPoints || 0) > 1) return true;
    return false;
  }

  // Client-side Canvas JPEG conversion & long-edge resize (~1600px) per spec section 6.1
  async function loadImageSource(file) {
    if (typeof createImageBitmap === 'function') {
      try {
        const bitmap = await createImageBitmap(file);
        return { source: bitmap, width: bitmap.width, height: bitmap.height, cleanup: () => bitmap.close() };
      } catch (_) {
        // Fallback to HTMLImageElement (helps iOS Safari with HEIC / direct camera captures)
      }
    }
    const objUrl = URL.createObjectURL(file);
    try {
      const img = await new Promise((resolve, reject) => {
        const el = new Image();
        el.onload = () => resolve(el);
        el.onerror = (err) => reject(err);
        el.src = objUrl;
      });
      return {
        source: img,
        width: img.naturalWidth || img.width,
        height: img.naturalHeight || img.height,
        cleanup: () => URL.revokeObjectURL(objUrl)
      };
    } catch (err) {
      URL.revokeObjectURL(objUrl);
      throw err;
    }
  }

  async function convertAndResizeImage(file, maxPx = 1600) {
    const lowerName = (file.name || '').toLowerCase();
    const isHeic = file.type === 'image/heic' || file.type === 'image/heif' || lowerName.endsWith('.heic') || lowerName.endsWith('.heif');
    try {
      const loaded = await loadImageSource(file);
      let w = loaded.width;
      let h = loaded.height;
      if (w > maxPx || h > maxPx) {
        if (w >= h) {
          h = Math.max(1, Math.round((h * maxPx) / w));
          w = maxPx;
        } else {
          w = Math.max(1, Math.round((w * maxPx) / h));
          h = maxPx;
        }
      }
      const canvas = document.createElement('canvas');
      canvas.width = w;
      canvas.height = h;
      const ctx = canvas.getContext('2d');
      ctx.drawImage(loaded.source, 0, 0, w, h);
      loaded.cleanup();
      const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.85));
      if (!blob) throw new Error('JPEG変換に失敗しました');
      return new File([blob], 'voucher.jpg', { type: 'image/jpeg' });
    } catch (e) {
      if (isHeic) {
        throw new Error('お使いのブラウザで HEIC 画像を変換できませんでした。iPhone の「設定 > カメラ > フォーマット > 互換性優先」にするか、JPEG 形式で選択してください。');
      }
      // Fallback: let server validate & resize JPEG/PNG/WebP directly
      return file;
    }
  }

  async function releaseWakeLock() {
    if (state.wakeLock) {
      try { await state.wakeLock.release(); } catch (_) {}
      state.wakeLock = null;
    }
  }

  async function requestWakeLock() {
    if ('wakeLock' in navigator) {
      try {
        state.wakeLock = await navigator.wakeLock.request('screen');
      } catch (_) {}
    }
  }

  // --- Global Meta & Banners ---

  async function loadMeta() {
    try {
      state.meta = await apiFetch('/api/meta');
      const footer = document.getElementById('footer-version');
      if (footer && state.meta) {
        footer.textContent = `otokuman ${state.meta.version || ''}`;
      }
    } catch (_) {}
    try {
      const catRes = await apiFetch('/api/categories');
      state.categories = catRes.categories || [];
    } catch (_) {}
    try {
      state.updateStatus = await apiFetch('/api/update/status');
    } catch (_) {
      state.updateStatus = null;
    }
    renderGlobalBanners();
  }

  function renderGlobalBanners() {
    const el = document.getElementById('global-banners');
    if (!el) return;
    const html = [];
    if (state.meta && state.meta.maintenance) {
      html.push('<div class="banner banner-danger"><span>アップデート処理中のため現在読み取り専用です。</span></div>');
    }
    if (state.meta && !state.meta.ocr_ready) {
      html.push(`<div class="banner banner-info"><span>OCR は現在利用できません（${esc(state.meta.ocr_detail)}）。写真保存と手動入力は通常通り利用できます。</span><a href="#settings" id="btn-banner-ocr" class="btn btn-sm btn-secondary">OCR モデル設定</a></div>`);
    }
    if (state.meta && state.meta.has_failed_notifications) {
      html.push('<div class="banner banner-danger"><span>失敗した期限通知があります。</span><a href="#settings" class="btn btn-sm btn-secondary">設定で確認</a></div>');
    }
    const hasUpdate = state.updateStatus && state.updateStatus.update_available;
    const dotDesktop = document.getElementById('update-dot-desktop');
    const dotMobile = document.getElementById('update-dot-mobile');
    if (dotDesktop) dotDesktop.classList.toggle('hidden', !hasUpdate);
    if (dotMobile) dotMobile.classList.toggle('hidden', !hasUpdate);
    if (hasUpdate) {
      html.push(`<div class="banner banner-warn"><span>新しいバージョン (${esc(state.updateStatus.latest_version)}) が利用可能です。</span><a href="#settings" id="btn-banner-update" class="btn btn-sm btn-secondary">更新を確認</a></div>`);
    }
    el.innerHTML = html.join('');
    const bannerOcrBtn = document.getElementById('btn-banner-ocr');
    if (bannerOcrBtn) {
      bannerOcrBtn.addEventListener('click', (e) => {
        e.preventDefault();
        const scrollToOcr = () => {
          const sec = document.getElementById('ocr-card');
          if (sec) sec.scrollIntoView({ behavior: 'smooth', block: 'start' });
        };
        if (location.hash === '#settings') {
          scrollToOcr();
        } else {
          location.hash = '#settings';
          setTimeout(scrollToOcr, 250);
        }
      });
    }
    const bannerUpdateBtn = document.getElementById('btn-banner-update');
    if (bannerUpdateBtn) {
      bannerUpdateBtn.addEventListener('click', (e) => {
        e.preventDefault();
        const scrollToUpdate = () => {
          const card = document.getElementById('update-card');
          if (card) card.scrollIntoView({ behavior: 'smooth', block: 'start' });
        };
        if (location.hash === '#settings') {
          scrollToUpdate();
        } else {
          location.hash = '#settings';
          setTimeout(scrollToUpdate, 300);
        }
      });
    }
  }

  // --- Router ---

  function setActiveNav(key) {
    document.querySelectorAll('[data-nav]').forEach((a) => {
      a.classList.toggle('active', a.getAttribute('data-nav') === key);
    });
  }

  async function route() {
    const hash = location.hash || '#list';
    const isPresent = hash.startsWith('#present/');
    document.body.classList.toggle('present-mode', isPresent);
    if (!isPresent) {
      await releaseWakeLock();
    }

    if (hash === '#list' || hash === '') {
      setActiveNav('list');
      await renderListView();
    } else if (hash === '#new') {
      setActiveNav('new');
      await renderFormView(null);
    } else if (hash.startsWith('#edit/')) {
      setActiveNav('new');
      await renderFormView(Number(hash.slice('#edit/'.length)));
    } else if (hash.startsWith('#voucher/')) {
      setActiveNav('list');
      await renderDetailView(Number(hash.slice('#voucher/'.length)));
    } else if (hash.startsWith('#present/')) {
      await renderPresentView(Number(hash.slice('#present/'.length)));
    } else if (hash === '#history') {
      setActiveNav('history');
      await renderHistoryView();
    } else if (hash === '#settings') {
      setActiveNav('settings');
      await renderSettingsView();
    } else {
      location.hash = '#list';
    }
  }

  // --- View 1: Voucher List ---

  async function renderListView() {
    const main = document.getElementById('app-main');
    const catOpts = ['<option value="">すべてのジャンル</option>']
      .concat(state.categories.map((c) => `<option value="${c.id}" ${String(c.id) === state.filters.category ? 'selected' : ''}>${esc(c.name)}</option>`))
      .join('');

    main.innerHTML = `
      <div class="card">
        <div class="status-tabs" role="tablist" aria-label="ステータス切替">
          <button type="button" class="status-tab ${state.filters.status === 'active' ? 'active' : ''}" data-status-tab="active" role="tab" aria-selected="${state.filters.status === 'active'}">
            利用可能 <span class="tab-count" id="tab-count-active">-</span>
          </button>
          <button type="button" class="status-tab ${state.filters.status === 'closed' ? 'active' : ''}" data-status-tab="closed" role="tab" aria-selected="${state.filters.status === 'closed'}">
            ✓ 利用完了 <span class="tab-count" id="tab-count-closed">-</span>
          </button>
          <button type="button" class="status-tab ${state.filters.status === 'all' ? 'active' : ''}" data-status-tab="all" role="tab" aria-selected="${state.filters.status === 'all'}">
            すべて <span class="tab-count" id="tab-count-all">-</span>
          </button>
        </div>
        <div class="filter-bar">
          <input type="search" id="f-q" placeholder="発行元・券名・メモで検索..." value="${esc(state.filters.q)}">
          <select id="f-status">
            <option value="active" ${state.filters.status === 'active' ? 'selected' : ''}>利用可能・利用中</option>
            <option value="closed" ${state.filters.status === 'closed' ? 'selected' : ''}>利用完了</option>
            <option value="all" ${state.filters.status === 'all' ? 'selected' : ''}>すべて</option>
            <option value="available" ${state.filters.status === 'available' ? 'selected' : ''}>利用可能のみ</option>
            <option value="partially_used" ${state.filters.status === 'partially_used' ? 'selected' : ''}>一部利用中のみ</option>
            <option value="upcoming" ${state.filters.status === 'upcoming' ? 'selected' : ''}>利用開始前</option>
            <option value="expired" ${state.filters.status === 'expired' ? 'selected' : ''}>期限切れ</option>
          </select>
          <select id="f-category">${catOpts}</select>
          <select id="f-expiring">
            <option value="" ${state.filters.expiring_within === '' ? 'selected' : ''}>期限指定なし</option>
            <option value="7" ${state.filters.expiring_within === '7' ? 'selected' : ''}>7日以内</option>
            <option value="30" ${state.filters.expiring_within === '30' ? 'selected' : ''}>30日以内</option>
          </select>
          <select id="f-sort">
            <option value="expires" ${state.filters.sort === 'expires' ? 'selected' : ''}>期限が近い順</option>
            <option value="created" ${state.filters.sort === 'created' ? 'selected' : ''}>登録が新しい順</option>
            <option value="remaining" ${state.filters.sort === 'remaining' ? 'selected' : ''}>残高が多い順</option>
            <option value="issuer" ${state.filters.sort === 'issuer' ? 'selected' : ''}>発行元順</option>
          </select>
        </div>
        <div id="voucher-list-body"><p>読み込み中...</p></div>
      </div>
    `;

    const syncStatusTabs = () => {
      document.querySelectorAll('[data-status-tab]').forEach((btn) => {
        const isActive = btn.getAttribute('data-status-tab') === state.filters.status;
        btn.classList.toggle('active', isActive);
        btn.setAttribute('aria-selected', String(isActive));
      });
    };

    const reload = async () => {
      state.filters.q = document.getElementById('f-q').value;
      state.filters.status = document.getElementById('f-status').value;
      state.filters.category = document.getElementById('f-category').value;
      state.filters.expiring_within = document.getElementById('f-expiring').value;
      state.filters.sort = document.getElementById('f-sort').value;
      syncStatusTabs();

      const qs = new URLSearchParams();
      if (state.filters.q.trim()) qs.set('q', state.filters.q.trim());
      if (state.filters.status) qs.set('status', state.filters.status);
      if (state.filters.category) qs.set('category', state.filters.category);
      if (state.filters.expiring_within) qs.set('expiring_within', state.filters.expiring_within);
      if (state.filters.sort) qs.set('sort', state.filters.sort);

      const body = document.getElementById('voucher-list-body');
      try {
        const res = await apiFetch('/api/vouchers?' + qs.toString());
        const items = res.vouchers || [];
        const counts = res.status_counts || null;
        if (counts) {
          const elActive = document.getElementById('tab-count-active');
          const elClosed = document.getElementById('tab-count-closed');
          const elAll = document.getElementById('tab-count-all');
          if (elActive) elActive.textContent = String(counts.active ?? 0);
          if (elClosed) elClosed.textContent = String(counts.closed ?? 0);
          if (elAll) elAll.textContent = String(counts.all ?? 0);
        }
        if (items.length === 0) {
          if (state.filters.status === 'active' && counts && counts.closed > 0) {
            body.innerHTML = `<div style="color:var(--muted);text-align:center;padding:24px 0;">
              <p style="margin:0 0 12px;">利用可能な優待券・ポイントはありません。<br>利用完了済みの優待券が <strong>${counts.closed}件</strong> あります。</p>
              <div class="btn-group" style="justify-content:center;">
                <button type="button" id="btn-empty-show-closed" class="btn btn-secondary">✓ 利用完了を見る</button>
                <a href="#new" class="btn btn-primary">新しく登録する</a>
              </div>
            </div>`;
            const btnShowClosed = document.getElementById('btn-empty-show-closed');
            if (btnShowClosed) {
              btnShowClosed.addEventListener('click', () => {
                document.getElementById('f-status').value = 'closed';
                document.getElementById('f-expiring').value = '';
                reload();
              });
            }
          } else if (state.filters.status === 'closed') {
            body.innerHTML = '<p style="color:var(--muted);text-align:center;padding:24px 0;">利用完了済みの優待券・ポイントはまだありません。</p>';
          } else {
            body.innerHTML = '<p style="color:var(--muted);text-align:center;padding:24px 0;">該当する優待券・ポイントはありません。<br><a href="#new" class="btn btn-primary" style="margin-top:12px;">新しく登録する</a></p>';
          }
          return;
        }
        body.innerHTML = '<div class="voucher-grid">' + items.map((v) => {
          const pct = v.initial_amount > 0 ? Math.min(100, Math.round((v.remaining_amount / v.initial_amount) * 100)) : 0;
          let expBadge = '';
          if (v.expiring_soon && v.days_until_expiry !== undefined && v.days_until_expiry !== null) {
            const txt = v.days_until_expiry === 0 ? '本日まで' : `あと${v.days_until_expiry}日`;
            expBadge = `<span class="badge badge-expiring">${txt}</span>`;
          }
          const expLine = v.expires_at ? `有効期限: ${esc(v.expires_at)}` : '有効期限: 無期限';
          const isDone = v.status === 'closed';
          return `
            <div class="card voucher-card${isDone ? ' voucher-card-done' : ''}" data-voucher-id="${v.id}">
              <div class="card-header">
                <div>
                  <div class="voucher-issuer">${esc(v.issuer)}${v.category_name ? ' ・ ' + esc(v.category_name) : ''}</div>
                  <div class="voucher-title">${esc(v.title)}</div>
                </div>
                <div style="display:flex;flex-direction:column;align-items:flex-end;gap:4px;">
                  ${voucherBadgeHtml(v)}
                  ${expBadge}
                </div>
              </div>
              <div class="voucher-balance${isDone ? ' voucher-balance-done' : ''}">${fmtNum(v.remaining_amount)}<small> / ${fmtNum(v.initial_amount)} ${esc(v.unit)}</small></div>
              <div class="progress-bar"><div class="progress-fill" style="width:${pct}%"></div></div>
              <div style="display:flex;justify-content:space-between;align-items:center;font-size:0.82rem;color:var(--muted);">
                <span>${expLine}</span>
                ${v.code && !isDone ? `<a href="#present/${v.id}" class="btn btn-sm btn-secondary present-link">店頭提示</a>` : ''}
              </div>
            </div>
          `;
        }).join('') + '</div>';

        body.querySelectorAll('.voucher-card').forEach((card) => {
          card.addEventListener('click', (e) => {
            if (e.target.closest('.present-link')) return;
            location.hash = '#voucher/' + card.getAttribute('data-voucher-id');
          });
        });
      } catch (err) {
        body.innerHTML = `<div class="banner banner-danger">${esc(err.message)}</div>`;
      }
    };

    document.querySelectorAll('[data-status-tab]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const nextStatus = btn.getAttribute('data-status-tab');
        document.getElementById('f-status').value = nextStatus;
        if (nextStatus === 'closed') {
          document.getElementById('f-expiring').value = '';
        }
        reload();
      });
    });

    ['f-status', 'f-category', 'f-expiring', 'f-sort'].forEach((id) => {
      document.getElementById(id).addEventListener('change', reload);
    });
    let searchTimer;
    document.getElementById('f-q').addEventListener('input', () => {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(reload, 250);
    });

    await reload();
  }

  // --- View 2: Create / Edit Form with Photo + OCR Side-by-Side Confirmation ---

  async function renderFormView(editId) {
    const main = document.getElementById('app-main');
    let existing = null;
    let attachedImages = [];
    if (editId) {
      try {
        const res = await apiFetch(`/api/vouchers/${editId}`);
        existing = res.voucher;
        attachedImages = res.images || [];
      } catch (err) {
        main.innerHTML = `<div class="banner banner-danger">${esc(err.message)}</div>`;
        return;
      }
    }

    const uploadedImages = attachedImages.map((img) => ({ id: img.id, role: img.role }));
    let reviewFlags = {};
    let codeSource = '';

    const catOpts = ['<option value="">未設定</option>']
      .concat(state.categories.map((c) => `<option value="${c.id}" ${existing && existing.category_id === c.id ? 'selected' : ''}>${esc(c.name)}</option>`))
      .join('');

    const isMobile = isMobileCameraDevice();
    main.innerHTML = `
      <div class="card">
        <h2 style="margin-top:0;">${editId ? '優待券の編集' : '優待券・ポイントの新規登録'}</h2>

        ${!editId ? `
        <div class="card" style="background:#f9fafb;">
          <label>${isMobile ? '券面の写真をカメラ撮影・選択（複数枚可・写真なしでも登録できます）' : '券面の写真を選択（複数枚可・写真なしでも登録できます）'}</label>
          <div class="photo-controls" style="margin-bottom:8px;">
            <select id="upload-role">
              <option value="front">表面</option>
              <option value="back">裏面</option>
              <option value="other">その他</option>
            </select>
            ${isMobile ? `
            <div class="photo-action-group">
              <label for="camera-input" class="btn btn-primary photo-action-btn">📷 カメラで撮影</label>
              <input type="file" id="camera-input" accept="image/*" capture="environment" class="sr-only-input">
              <label for="photo-input" class="btn btn-secondary photo-action-btn">🖼️ 写真を選択</label>
              <input type="file" id="photo-input" accept="image/*" class="sr-only-input">
            </div>
            ` : `
            <input type="file" id="photo-input" accept="image/*">
            `}
          </div>
          <div id="upload-status" class="ocr-progress-box hidden" aria-live="polite"></div>
          <div id="dup-warning" class="banner banner-warn hidden" style="margin-top:8px;"></div>
          <div id="ocr-warnings" class="banner banner-warn hidden" style="margin-top:8px;"></div>
        </div>
        ` : ''}

        <div class="confirm-layout">
          <div class="preview-box" id="image-preview-box">
            <div style="font-size:0.85rem;color:var(--muted);margin-bottom:6px;">券面確認プレビュー（金額・期限・券番号を元画像と見比べて確認してください）</div>
            <div id="preview-images">${uploadedImages.length === 0 ? '<p style="color:var(--muted);font-size:0.85rem;">画像は未添付です</p>' : ''}</div>
          </div>

          <form id="voucher-form">
            <div class="field" id="field-issuer">
              <label for="v-issuer">発行元（会社名など） *</label>
              <input id="v-issuer" required value="${esc(existing ? existing.issuer : '')}" placeholder="例: ○○外食グループ">
            </div>
            <div class="field" id="field-title">
              <label for="v-title">券種名・内容 *</label>
              <input id="v-title" required value="${esc(existing ? existing.title : '')}" placeholder="例: 株主優待食事券">
            </div>
            <div class="form-row">
              <div class="field">
                <label for="v-category">ジャンル</label>
                <select id="v-category">${catOpts}</select>
              </div>
              <div class="field">
                <label for="v-kind">種別 *</label>
                <select id="v-kind">
                  <option value="amount" ${!existing || existing.kind === 'amount' ? 'selected' : ''}>金額券（円）</option>
                  <option value="points" ${existing && existing.kind === 'points' ? 'selected' : ''}>ポイント（pt）</option>
                  <option value="ticket" ${existing && existing.kind === 'ticket' ? 'selected' : ''}>枚数・回数券（枚/回）</option>
                </select>
              </div>
            </div>
            <div class="form-row">
              <div class="field" id="field-initial_amount">
                <label for="v-amount">初期残高（整数） * <span id="badge-amount"></span></label>
                <input id="v-amount" type="number" min="0" step="1" required ${editId ? 'disabled' : ''} value="${existing ? existing.initial_amount : ''}" placeholder="例: 10000">
              </div>
              <div class="field">
                <label for="v-unit">単位 *</label>
                <input id="v-unit" required value="${esc(existing ? existing.unit : '円')}" placeholder="円 / pt / 枚 / 回">
              </div>
            </div>
            <div class="form-row">
              <div class="field" id="field-valid_from">
                <label for="v-valid-from">利用開始日 <span id="badge-valid-from"></span></label>
                <input id="v-valid-from" type="date" value="${esc(existing && existing.valid_from ? existing.valid_from : '')}">
              </div>
              <div class="field" id="field-expires_at">
                <label for="v-expires">有効期限（当日末まで有効） <span id="badge-expires"></span></label>
                <input id="v-expires" type="date" value="${esc(existing && existing.expires_at ? existing.expires_at : '')}">
              </div>
            </div>
            <div class="form-row">
              <div class="field" id="field-code">
                <label for="v-code">券番号・PIN・バーコード値 <span id="badge-code"></span></label>
                <input id="v-code" value="${esc(existing && existing.code ? existing.code : '')}" placeholder="任意">
              </div>
              <div class="field">
                <label for="v-code-format">コード形式</label>
                <select id="v-code-format">
                  <option value="">自動 / なし</option>
                  <option value="QR" ${existing && existing.code_format === 'QR' ? 'selected' : ''}>QR</option>
                  <option value="CODE128" ${existing && existing.code_format === 'CODE128' ? 'selected' : ''}>CODE128</option>
                  <option value="EAN13" ${existing && existing.code_format === 'EAN13' ? 'selected' : ''}>EAN13</option>
                  <option value="CODE39" ${existing && existing.code_format === 'CODE39' ? 'selected' : ''}>CODE39</option>
                </select>
              </div>
            </div>
            <div class="field">
              <label for="v-conditions">利用条件・対象店舗</label>
              <textarea id="v-conditions" rows="2" placeholder="任意">${esc(existing && existing.conditions ? existing.conditions : '')}</textarea>
            </div>
            <div class="field">
              <label for="v-memo">メモ</label>
              <textarea id="v-memo" rows="2" placeholder="任意">${esc(existing && existing.memo ? existing.memo : '')}</textarea>
            </div>
            <div class="btn-group">
              <button type="submit" class="btn btn-primary">${editId ? '変更を保存' : '確認して登録'}</button>
              <a href="${editId ? '#voucher/' + editId : '#list'}" class="btn btn-secondary">キャンセル</a>
            </div>
          </form>
        </div>
      </div>
    `;

    function renderPreviews() {
      const box = document.getElementById('preview-images');
      if (!box) return;
      if (uploadedImages.length === 0) {
        box.innerHTML = '<p style="color:var(--muted);font-size:0.85rem;">画像は未添付です</p>';
        return;
      }
      box.innerHTML = uploadedImages.map((img, i) => `
        <div style="margin-bottom:8px;">
          <img src="/api/images/${img.id}" alt="券面画像 ${i + 1}">
          <div style="font-size:0.8rem;color:var(--muted);">${img.role === 'front' ? '表面' : img.role === 'back' ? '裏面' : 'その他'}</div>
        </div>
      `).join('');
    }
    renderPreviews();

    function applyReviewBadges() {
      const setFlag = (fieldId, badgeId, isReview, customBadgeHtml) => {
        const f = document.getElementById(fieldId);
        const b = document.getElementById(badgeId);
        if (f) f.classList.toggle('needs-review', !!isReview);
        if (b) b.innerHTML = customBadgeHtml || (isReview ? '<span class="badge badge-review">要確認</span>' : '');
      };
      setFlag('field-initial_amount', 'badge-amount', reviewFlags.initial_amount);
      setFlag('field-valid_from', 'badge-valid-from', reviewFlags.valid_from);
      setFlag('field-expires_at', 'badge-expires', reviewFlags.expires_at);
      if (codeSource === 'barcode') {
        setFlag('field-code', 'badge-code', false, '<span class="badge badge-barcode">バーコード読取</span>');
      } else {
        setFlag('field-code', 'badge-code', reviewFlags.code);
      }
    }

    // Auto-update unit when kind changes on new form
    if (!editId) {
      document.getElementById('v-kind').addEventListener('change', (e) => {
        const u = document.getElementById('v-unit');
        if (e.target.value === 'points') u.value = 'pt';
        else if (e.target.value === 'ticket') u.value = '枚';
        else u.value = '円';
      });
    }

    let ocrElapsedTimer = null;
    let lastOcrRenderKey = '';

    function stopOcrElapsedTimer() {
      if (ocrElapsedTimer) {
        clearInterval(ocrElapsedTimer);
        ocrElapsedTimer = null;
      }
    }

    function renderOcrProgress(mode, title, detail, startedAtMs) {
      const statusEl = document.getElementById('upload-status');
      if (!statusEl) return;
      const elapsedSec = startedAtMs ? Math.max(0, Math.floor((Date.now() - startedAtMs) / 1000)) : 0;
      const renderKey = `${mode}|${title}|${detail}`;
      if (mode === 'busy' && renderKey === lastOcrRenderKey) {
        const secEl = document.getElementById('ocr-elapsed-sec');
        if (secEl) secEl.textContent = String(elapsedSec);
        return;
      }
      lastOcrRenderKey = renderKey;
      statusEl.classList.remove('hidden', 'ocr-progress-busy', 'ocr-progress-done', 'ocr-progress-warn');

      if (mode === 'busy') {
        statusEl.classList.add('ocr-progress-busy');
        statusEl.innerHTML = `
          <div class="ocr-progress-row">
            <span class="spinner" aria-hidden="true"></span>
            <div class="ocr-progress-text">
              <strong>${esc(title)}</strong>
              <div class="ocr-progress-detail">${esc(detail)}（経過: <span id="ocr-elapsed-sec">${elapsedSec}</span>秒）</div>
            </div>
          </div>
          <div class="ocr-progress-bar"><div class="ocr-progress-bar-indeterminate"></div></div>
        `;
      } else if (mode === 'done') {
        statusEl.classList.add('ocr-progress-done');
        statusEl.innerHTML = `
          <div class="ocr-progress-row">
            <span aria-hidden="true">✅</span>
            <div class="ocr-progress-text">
              <strong>${esc(title)}（${elapsedSec}秒）</strong>
              <div class="ocr-progress-detail">${esc(detail)}</div>
            </div>
          </div>
        `;
      } else {
        statusEl.classList.add('ocr-progress-warn');
        statusEl.innerHTML = `
          <div class="ocr-progress-row">
            <span aria-hidden="true">⚠️</span>
            <div class="ocr-progress-text">
              <strong>${esc(title)}</strong>
              <div class="ocr-progress-detail">${esc(detail)}</div>
            </div>
          </div>
        `;
      }
    }

    async function handlePhotoFileSelected(inputEl) {
      const file = inputEl.files && inputEl.files[0];
      if (!file) return;
      const dupEl = document.getElementById('dup-warning');
      const warnEl = document.getElementById('ocr-warnings');
      const startedAt = Date.now();

      stopOcrElapsedTimer();
      let currentTitle = '画像を最適化してアップロード中...';
      let currentDetail = 'しばらくお待ちください';
      renderOcrProgress('busy', currentTitle, currentDetail, startedAt);
      ocrElapsedTimer = setInterval(() => {
        const secEl = document.getElementById('ocr-elapsed-sec');
        if (secEl) {
          secEl.textContent = String(Math.max(0, Math.floor((Date.now() - startedAt) / 1000)));
        } else {
          stopOcrElapsedTimer();
        }
      }, 1000);

      try {
        const prepared = await convertAndResizeImage(file, 1600);
        const fd = new FormData();
        fd.append('file', prepared);
        fd.append('role', document.getElementById('upload-role').value);

        const upRes = await apiFetch('/api/uploads', { method: 'POST', body: fd });
        uploadedImages.push({ id: upRes.image.id, role: upRes.image.role });
        renderPreviews();

        if (upRes.duplicate_warning) {
          dupEl.textContent = upRes.duplicate_warning;
          dupEl.classList.remove('hidden');
        }

        // Start async OCR
        currentTitle = '文字起こし中...';
        currentDetail = 'バーコード・券面の文字を AI で読み取っています（この間に手動入力もできます）';
        renderOcrProgress('busy', currentTitle, currentDetail, startedAt);
        const job = await apiFetch(`/api/uploads/${upRes.image.id}/ocr`, { method: 'POST' });

        // Poll OCR job
        let finished = false;
        for (let i = 0; i < 180; i++) {
          await new Promise((r) => setTimeout(r, 1000));
          const st = await apiFetch(`/api/ocr/${job.job_id}`);
          if (st.status === 'queued') {
            currentTitle = '文字起こし待機中...';
            currentDetail = '前の読み取り処理の完了を待っています（手動入力もそのまま行えます）';
            renderOcrProgress('busy', currentTitle, currentDetail, startedAt);
            continue;
          }
          if (st.status === 'running') {
            currentTitle = '文字起こし中...';
            currentDetail = 'バーコード・券面の文字を AI で読み取っています（手動入力もそのまま行えます）';
            renderOcrProgress('busy', currentTitle, currentDetail, startedAt);
            continue;
          }
          if (st.status === 'done' || st.status === 'failed') {
            finished = true;
            stopOcrElapsedTimer();
            if (st.result) {
              const r = st.result;
              if (r.issuer && !document.getElementById('v-issuer').value) document.getElementById('v-issuer').value = r.issuer;
              if (r.title && !document.getElementById('v-title').value) document.getElementById('v-title').value = r.title;
              if (r.kind) document.getElementById('v-kind').value = r.kind;
              if (r.initial_amount !== null && r.initial_amount !== undefined && !document.getElementById('v-amount').value) {
                document.getElementById('v-amount').value = r.initial_amount;
              }
              if (r.unit) document.getElementById('v-unit').value = r.unit;
              if (r.valid_from) document.getElementById('v-valid-from').value = r.valid_from;
              if (r.expires_at) document.getElementById('v-expires').value = r.expires_at;
              if (r.code) document.getElementById('v-code').value = r.code;
              if (r.code_format) document.getElementById('v-code-format').value = r.code_format;
              if (r.conditions && !document.getElementById('v-conditions').value) document.getElementById('v-conditions').value = r.conditions;
              if (r.category_guess) {
                const found = state.categories.find((c) => c.name === r.category_guess);
                if (found) document.getElementById('v-category').value = String(found.id);
              }
              reviewFlags = r.needs_review || {};
              codeSource = r.code_source || '';
              applyReviewBadges();

              if (r.warnings && r.warnings.length > 0) {
                warnEl.textContent = r.warnings.join(' / ');
                warnEl.classList.remove('hidden');
              }
              if (r.fallback_manual) {
                renderOcrProgress('warn', '自動読み取りに失敗しました', '元画像を確認しながら手動で入力してください。', startedAt);
              } else {
                renderOcrProgress('done', '文字起こし完了', '元画像と見比べて内容を確認・修正してから登録してください。', startedAt);
                showToast('文字起こしが完了しました');
              }
            } else {
              renderOcrProgress('warn', '自動読み取りに失敗しました', st.error || '手動入力をご利用ください。', startedAt);
            }
            break;
          }
        }
        if (!finished) {
          stopOcrElapsedTimer();
          renderOcrProgress('warn', '文字起こしがタイムアウトしました', '処理に時間がかかっています。元画像を見ながら手動入力できます。', startedAt);
        }
      } catch (err) {
        stopOcrElapsedTimer();
        renderOcrProgress('warn', 'アップロード・読み取りエラー', err.message, startedAt);
      }
      inputEl.value = '';
    }

    const cameraInput = document.getElementById('camera-input');
    if (cameraInput) {
      cameraInput.addEventListener('change', () => handlePhotoFileSelected(cameraInput));
    }
    const photoInput = document.getElementById('photo-input');
    if (photoInput) {
      photoInput.addEventListener('change', () => handlePhotoFileSelected(photoInput));
    }

    document.getElementById('voucher-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const catVal = document.getElementById('v-category').value;
      const payload = {
        issuer: document.getElementById('v-issuer').value.trim(),
        title: document.getElementById('v-title').value.trim(),
        category_id: catVal ? Number(catVal) : null,
        kind: document.getElementById('v-kind').value,
        unit: document.getElementById('v-unit').value.trim(),
        valid_from: document.getElementById('v-valid-from').value || null,
        expires_at: document.getElementById('v-expires').value || null,
        code: document.getElementById('v-code').value.trim() || null,
        code_format: document.getElementById('v-code-format').value || null,
        conditions: document.getElementById('v-conditions').value.trim() || null,
        memo: document.getElementById('v-memo').value.trim() || null
      };
      if (!editId) {
        payload.initial_amount = parseInt(document.getElementById('v-amount').value, 10);
        payload.image_ids = uploadedImages.map((i) => i.id);
      }

      try {
        if (editId) {
          await apiFetch(`/api/vouchers/${editId}`, { method: 'PUT', body: JSON.stringify(payload) });
          showToast('更新しました');
          location.hash = `#voucher/${editId}`;
        } else {
          const res = await apiFetch('/api/vouchers', { method: 'POST', body: JSON.stringify(payload) });
          showToast('登録しました');
          location.hash = `#voucher/${res.voucher.id}`;
        }
      } catch (err) {
        alert(err.message);
      }
    });
  }

  // --- View 3: Voucher Detail ---

  async function renderDetailView(id) {
    const main = document.getElementById('app-main');
    main.innerHTML = '<p>読み込み中...</p>';
    let data;
    try {
      data = await apiFetch(`/api/vouchers/${id}`);
    } catch (err) {
      main.innerHTML = `<div class="banner banner-danger">${esc(err.message)}</div><a href="#list" class="btn btn-secondary">一覧に戻る</a>`;
      return;
    }

    const v = data.voucher;
    const logs = data.usage_logs || [];
    const imgs = data.images || [];
    const canUse = !v.deleted_at && !v.closed_at && v.remaining_amount > 0;
    const isClosed = v.status === 'closed';
    const isDeleted = v.status === 'deleted';
    const statusBanner = isClosed
      ? (v.close_reason === 'abandoned'
          ? '<div class="banner banner-done-muted"><span>この優待券は「放棄」として利用完了になっています。利用履歴は下に保持されています。</span></div>'
          : '<div class="banner banner-done"><span>✓ 利用完了 — この優待券は利用完了しています。利用履歴は下に保持されています（削除されていません）。</span></div>')
      : (isDeleted
          ? '<div class="banner banner-danger"><span>この優待券は削除済みです（論理削除・履歴のみ保持）。</span></div>'
          : '');

    main.innerHTML = `
      <div class="card">
        <div class="card-header">
          <div>
            <div class="voucher-issuer">${esc(v.issuer)}${v.category_name ? ' ・ ' + esc(v.category_name) : ''}</div>
            <h2 style="margin:2px 0;">${esc(v.title)}</h2>
          </div>
          ${voucherBadgeHtml(v)}
        </div>

        ${statusBanner}

        <div class="voucher-balance${isClosed ? ' voucher-balance-done' : ''}" style="margin:8px 0 12px;">
          ${fmtNum(v.remaining_amount)} <small>/ ${fmtNum(v.initial_amount)} ${esc(v.unit)}</small>
        </div>

        <div class="btn-group" style="margin-bottom:14px;">
          ${v.code && !isClosed && !isDeleted ? `<a href="#present/${v.id}" class="btn btn-primary">店頭提示画面を開く</a>` : ''}
          ${canUse && v.kind === 'ticket' ? `<button id="btn-one-tap" class="btn btn-primary">1${esc(v.unit)}使う</button>` : ''}
          ${canUse ? `<button id="btn-toggle-use" class="btn btn-secondary">利用を登録</button>` : ''}
          ${!v.deleted_at && !v.closed_at ? `<button id="btn-toggle-adjust" class="btn btn-secondary">残高補正</button>` : ''}
          ${!v.deleted_at ? `<a href="#edit/${v.id}" class="btn btn-secondary">編集</a>` : ''}
          ${!v.deleted_at && !v.closed_at && v.remaining_amount > 0 ? `<button id="btn-close-used" class="btn btn-secondary">利用完了にする</button><button id="btn-close-abandon" class="btn btn-warn">放棄にする</button>` : ''}
          ${!v.deleted_at && v.closed_at ? `<button id="btn-reopen" class="btn btn-secondary">利用完了を解除</button>` : ''}
          ${!v.deleted_at ? `<button id="btn-delete" class="btn ${isClosed ? 'btn-danger-outline' : 'btn-danger'}">削除</button>` : ''}
        </div>

        <div id="use-panel" class="card hidden" style="background:#f9fafb;">
          <h3 style="margin-top:0;">利用登録</h3>
          <form id="use-form">
            <div class="form-row">
              <div class="field">
                <label for="use-amount">利用量 (${esc(v.unit)})</label>
                <input id="use-amount" type="number" min="1" max="${v.remaining_amount}" step="1" required value="${v.kind === 'ticket' ? 1 : ''}">
              </div>
              <div class="field">
                <label for="use-date">利用日</label>
                <input id="use-date" type="date" value="${todayDateStr()}">
              </div>
            </div>
            <div class="field">
              <label for="use-note">利用店舗・メモ</label>
              <input id="use-note" placeholder="任意">
            </div>
            <div class="btn-group">
              <button type="submit" class="btn btn-primary">登録する</button>
              <button type="button" id="btn-use-all" class="btn btn-secondary">全額 (${fmtNum(v.remaining_amount)}${esc(v.unit)}) 使う</button>
            </div>
          </form>
        </div>

        <div id="adjust-panel" class="card hidden" style="background:#f9fafb;">
          <h3 style="margin-top:0;">残高補正（誤入力訂正用）</h3>
          <form id="adjust-form">
            <div class="form-row">
              <div class="field">
                <label for="adj-amount">増減量（負の値も可、整数）</label>
                <input id="adj-amount" type="number" step="1" required placeholder="例: -500 または 500">
              </div>
              <div class="field">
                <label for="adj-note">補正理由メモ *</label>
                <input id="adj-note" required placeholder="必須">
              </div>
            </div>
            <button type="submit" class="btn btn-primary">補正を登録</button>
          </form>
        </div>

        <dl style="display:grid;grid-template-columns:120px 1fr;gap:6px 12px;font-size:0.92rem;margin:0;">
          <dt style="color:var(--muted);">利用開始日</dt><dd style="margin:0;">${esc(v.valid_from || '指定なし')}</dd>
          <dt style="color:var(--muted);">有効期限</dt><dd style="margin:0;">${esc(v.expires_at || '無期限')}</dd>
          <dt style="color:var(--muted);">券番号・PIN</dt><dd style="margin:0;font-family:monospace;">${esc(v.code || '未登録')}${v.code_format ? ' (' + esc(v.code_format) + ')' : ''}</dd>
          <dt style="color:var(--muted);">利用条件</dt><dd style="margin:0;white-space:pre-wrap;">${esc(v.conditions || '-')}</dd>
          <dt style="color:var(--muted);">メモ</dt><dd style="margin:0;white-space:pre-wrap;">${esc(v.memo || '-')}</dd>
        </dl>

        ${imgs.length > 0 ? `
        <h3 style="margin-bottom:8px;">添付画像</h3>
        <div class="thumb-list">
          ${imgs.map((im) => `<a href="/api/images/${im.id}" target="_blank" rel="noopener"><img src="/api/images/${im.id}" alt="券面画像"></a>`).join('')}
        </div>
        ` : ''}
      </div>

      <div class="card">
        <h3 style="margin-top:0;">利用履歴</h3>
        ${logs.length === 0 ? '<p style="color:var(--muted);">まだ利用履歴はありません。</p>' : logs.map((l) => {
          const typeLabel = l.entry_type === 'use' ? '利用' : l.entry_type === 'cancel' ? '取消' : '補正';
          const deltaCls = l.delta < 0 ? 'delta-neg' : 'delta-pos';
          const deltaTxt = (l.delta > 0 ? '+' : '') + fmtNum(l.delta) + v.unit;
          return `
            <div class="log-item">
              <div>
                <div><strong>${typeLabel}</strong> <span class="${deltaCls}">${deltaTxt}</span> ${l.canceled ? '<span class="badge badge-closed">取消済</span>' : ''}</div>
                <div style="font-size:0.82rem;color:var(--muted);">${esc(l.used_at.slice(0, 16).replace('T', ' '))}${l.note ? ' ・ ' + esc(l.note) : ''}</div>
              </div>
              ${l.entry_type === 'use' && !l.canceled ? `<button class="btn btn-sm btn-secondary btn-cancel-usage" data-usage-id="${l.id}">取り消し</button>` : ''}
            </div>
          `;
        }).join('')}
      </div>
    `;

    const oneTap = document.getElementById('btn-one-tap');
    if (oneTap) {
      oneTap.addEventListener('click', async () => {
        try {
          const res = await apiFetch(`/api/vouchers/${id}/usage`, { method: 'POST', body: JSON.stringify({ entry_type: 'use', amount: 1, note: 'ワンタップ利用' }) });
          const doneMsg = res.voucher && res.voucher.status === 'closed' ? '（利用完了になりました）' : '';
          showToast(`1${v.unit}利用しました${doneMsg}`);
          await renderDetailView(id);
        } catch (err) { alert(err.message); }
      });
    }

    const btnUse = document.getElementById('btn-toggle-use');
    if (btnUse) btnUse.addEventListener('click', () => document.getElementById('use-panel').classList.toggle('hidden'));

    const btnAdj = document.getElementById('btn-toggle-adjust');
    if (btnAdj) btnAdj.addEventListener('click', () => document.getElementById('adjust-panel').classList.toggle('hidden'));

    const btnUseAll = document.getElementById('btn-use-all');
    if (btnUseAll) {
      btnUseAll.addEventListener('click', () => {
        document.getElementById('use-amount').value = v.remaining_amount;
      });
    }

    const useForm = document.getElementById('use-form');
    if (useForm) {
      useForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        try {
          const payload = {
            entry_type: 'use',
            amount: parseInt(document.getElementById('use-amount').value, 10),
            note: document.getElementById('use-note').value.trim()
          };
          const usedDate = document.getElementById('use-date').value;
          if (usedDate) {
            payload.used_at = usedDate;
          }
          const res = await apiFetch(`/api/vouchers/${id}/usage`, {
            method: 'POST',
            body: JSON.stringify(payload)
          });
          const doneMsg = res.voucher && res.voucher.status === 'closed' ? '（利用完了になりました）' : '';
          showToast(`利用を登録しました${doneMsg}`);
          await renderDetailView(id);
        } catch (err) { alert(err.message); }
      });
    }

    const adjForm = document.getElementById('adjust-form');
    if (adjForm) {
      adjForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        try {
          await apiFetch(`/api/vouchers/${id}/usage`, {
            method: 'POST',
            body: JSON.stringify({
              entry_type: 'adjust',
              amount: parseInt(document.getElementById('adj-amount').value, 10),
              note: document.getElementById('adj-note').value.trim()
            })
          });
          showToast('残高を補正しました');
          await renderDetailView(id);
        } catch (err) { alert(err.message); }
      });
    }

    document.querySelectorAll('.btn-cancel-usage').forEach((btn) => {
      btn.addEventListener('click', async () => {
        if (!confirm('この利用履歴を取り消して残高を戻しますか？')) return;
        const uid = btn.getAttribute('data-usage-id');
        try {
          await apiFetch(`/api/usage/${uid}/cancel`, { method: 'POST', body: JSON.stringify({ note: '画面から取消' }) });
          showToast('利用を取り消しました');
          await renderDetailView(id);
        } catch (err) { alert(err.message); }
      });
    });

    const closeUsed = document.getElementById('btn-close-used');
    if (closeUsed) {
      closeUsed.addEventListener('click', async () => {
        if (!confirm('残高がある状態で「利用完了」にしますか？（履歴は保持され、後から解除できます）')) return;
        try {
          await apiFetch(`/api/vouchers/${id}/close`, { method: 'POST', body: JSON.stringify({ reason: 'manually_used' }) });
          showToast('利用完了にしました');
          await renderDetailView(id);
        } catch (err) { alert(err.message); }
      });
    }

    const closeAbandon = document.getElementById('btn-close-abandon');
    if (closeAbandon) {
      closeAbandon.addEventListener('click', async () => {
        if (!confirm('この券を「放棄」として利用完了にしますか？')) return;
        try {
          await apiFetch(`/api/vouchers/${id}/close`, { method: 'POST', body: JSON.stringify({ reason: 'abandoned' }) });
          showToast('放棄にしました');
          await renderDetailView(id);
        } catch (err) { alert(err.message); }
      });
    }

    const reopen = document.getElementById('btn-reopen');
    if (reopen) {
      reopen.addEventListener('click', async () => {
        try {
          await apiFetch(`/api/vouchers/${id}/reopen`, { method: 'POST', body: '{}' });
          showToast('利用完了を解除しました');
          await renderDetailView(id);
        } catch (err) { alert(err.message); }
      });
    }

    const del = document.getElementById('btn-delete');
    if (del) {
      del.addEventListener('click', async () => {
        if (!confirm('この優待券を削除しますか？（誤登録の取り消し用です。利用完了として履歴を残す場合は削除不要です。論理削除として履歴自体は保護されます）')) return;
        try {
          await apiFetch(`/api/vouchers/${id}`, { method: 'DELETE' });
          showToast('削除しました');
          location.hash = '#list';
        } catch (err) { alert(err.message); }
      });
    }
  }

  // --- View 4: Store Presentation Mode (店頭提示画面) ---

  async function renderPresentView(id) {
    await requestWakeLock();
    const main = document.getElementById('app-main');
    try {
      const data = await apiFetch(`/api/vouchers/${id}`);
      const v = data.voucher;
      main.innerHTML = `
        <div class="present-screen">
          <div style="font-size:1rem;color:#374151;font-weight:700;">${esc(v.issuer)}</div>
          <h1 style="margin:4px 0 8px;font-size:1.5rem;">${esc(v.title)}</h1>
          <div style="font-size:1.25rem;font-weight:800;color:var(--primary);margin-bottom:8px;">
            残高: ${fmtNum(v.remaining_amount)} ${esc(v.unit)}
            ${v.expires_at ? `（期限: ${esc(v.expires_at)}）` : ''}
          </div>
          ${v.code ? `
            <img class="present-barcode" src="/api/vouchers/${v.id}/barcode?ts=${Date.now()}" alt="バーコード">
            <div class="present-code">${esc(v.code)}</div>
          ` : '<p>券番号・バーコードは未登録です。</p>'}
          <div class="btn-group" style="margin-top:20px;">
            ${v.kind === 'ticket' && v.remaining_amount > 0 && !v.closed_at ? `<button id="present-use-one" class="btn btn-primary">1${esc(v.unit)}使った</button>` : ''}
            <a href="#voucher/${v.id}" class="btn btn-secondary">詳細画面に戻る</a>
          </div>
        </div>
      `;
      const useOne = document.getElementById('present-use-one');
      if (useOne) {
        useOne.addEventListener('click', async () => {
          try {
            const res = await apiFetch(`/api/vouchers/${id}/usage`, { method: 'POST', body: JSON.stringify({ entry_type: 'use', amount: 1, note: '店頭提示から利用' }) });
            const doneMsg = res.voucher && res.voucher.status === 'closed' ? '（利用完了になりました）' : '';
            showToast(`1${v.unit}利用を記録しました${doneMsg}`);
            await renderPresentView(id);
          } catch (err) { alert(err.message); }
        });
      }
    } catch (err) {
      main.innerHTML = `<div class="present-screen"><p>${esc(err.message)}</p><a href="#list" class="btn btn-secondary">戻る</a></div>`;
    }
  }

  // --- View 5: Global Usage History ---

  async function renderHistoryView() {
    const main = document.getElementById('app-main');
    main.innerHTML = '<div class="card"><h2 style="margin-top:0;">全体の利用履歴</h2><div id="history-body">読み込み中...</div></div>';
    try {
      const res = await apiFetch('/api/usage');
      const logs = res.usage_logs || [];
      const body = document.getElementById('history-body');
      if (logs.length === 0) {
        body.innerHTML = '<p style="color:var(--muted);">まだ利用履歴はありません。</p>';
        return;
      }
      body.innerHTML = logs.map((l) => {
        const typeLabel = l.entry_type === 'use' ? '利用' : l.entry_type === 'cancel' ? '取消' : '補正';
        const cls = l.delta < 0 ? 'delta-neg' : 'delta-pos';
        const dTxt = (l.delta > 0 ? '+' : '') + fmtNum(l.delta) + (l.voucher_unit || '');
        return `
          <div class="log-item">
            <div>
              <div><a href="#voucher/${l.voucher_id}" style="color:var(--text);font-weight:700;text-decoration:none;">${esc(l.voucher_issuer)} ${esc(l.voucher_title)}</a></div>
              <div style="font-size:0.84rem;color:var(--muted);">${typeLabel} ・ ${esc(l.used_at.slice(0, 16).replace('T', ' '))}${l.note ? ' ・ ' + esc(l.note) : ''}</div>
            </div>
            <div class="${cls}">${dTxt}</div>
          </div>
        `;
      }).join('');
    } catch (err) {
      document.getElementById('history-body').innerHTML = `<div class="banner banner-danger">${esc(err.message)}</div>`;
    }
  }

  // --- View 6: Settings (Categories, Webhook Destinations/Test/Retry, Self-Update) ---

  async function renderSettingsView() {
    const main = document.getElementById('app-main');
    main.innerHTML = '<p>読み込み中...</p>';

    await loadMeta();
    let dests = [];
    try {
      const dRes = await apiFetch('/api/notify/destinations');
      dests = dRes.destinations || [];
    } catch (_) {}

    let ocrModels = { provider: 'ollama', current_model: '', ocr_ready: false, ocr_detail: '', rapidocr_ready: false, rapidocr_detail: '', ollama_error: '', installed_models: [], recommended_models: [] };
    try {
      ocrModels = await apiFetch('/api/ocr/models');
    } catch (_) {}

    let secStatus = { basic_lock: { enabled: false, username: 'otokuman', source: '', locked_by_config: false }, tls: { enabled: false, mode: 'disabled', is_self_signed: true, cert_file: '', key_file: '', not_after: '', exists: false }, tls_error: '', tls_cert_cfg: '', tls_key_cfg: '' };
    try {
      secStatus = await apiFetch('/api/security/status');
    } catch (_) {}

    const up = state.updateStatus;
    const activeProvider = ocrModels.provider || 'ollama';
    const installedNames = new Set((ocrModels.installed_models || []).map((m) => m.name));
    const fmtSizeGB = (bytes) => (bytes && bytes > 0 ? ` (${(bytes / (1024 * 1024 * 1024)).toFixed(1)} GB)` : '');

    const emptyModelLabel = activeProvider === 'rapidocr'
      ? '未設定（RapidOCR + ルール解析のみ・最速 1〜2秒）'
      : '未設定（OCR 無効・手動入力のみ）';
    const modelOptions = [`<option value="">${emptyModelLabel}</option>`];
    (ocrModels.installed_models || []).forEach((m) => {
      const sel = ocrModels.current_model === m.name ? 'selected' : '';
      const param = m.parameter_size ? ` / ${m.parameter_size}` : '';
      modelOptions.push(`<option value="${esc(m.name)}" ${sel}>${esc(m.name)}${esc(param)}${esc(fmtSizeGB(m.size_bytes))}</option>`);
    });
    if (ocrModels.current_model && !installedNames.has(ocrModels.current_model)) {
      modelOptions.push(`<option value="${esc(ocrModels.current_model)}" selected>${esc(ocrModels.current_model)}（Ollama に未導入）</option>`);
    }

    main.innerHTML = `
      <div class="card" id="ocr-card">
        <div class="card-header">
          <h2 style="margin:0;">OCR エンジン・モデル設定</h2>
          <span class="badge ${ocrModels.ocr_ready ? 'badge-available' : 'badge-closed'}">${ocrModels.ocr_ready ? '利用可能' : '利用不可'}</span>
        </div>
        <div style="font-size:0.88rem;color:var(--muted);margin-bottom:10px;">
          現在の状態: ${esc(ocrModels.ocr_detail || '未確認')}
          ${ocrModels.ollama_error ? `<div style="color:var(--danger);margin-top:4px;">Ollama 取得エラー: ${esc(ocrModels.ollama_error)}</div>` : ''}
        </div>
        <form id="ocr-model-form">
          <div class="field">
            <label for="ocr-provider-select">使用するローカル OCR エンジン</label>
            <select id="ocr-provider-select">
              <option value="rapidocr" ${activeProvider === 'rapidocr' ? 'selected' : ''}>RapidOCR + Ollama テキスト分析（高速 2〜5秒・おすすめ）${ocrModels.rapidocr_ready ? ' [導入済]' : ' [未導入]'}</option>
              <option value="ollama" ${activeProvider === 'ollama' ? 'selected' : ''}>Ollama VLM 単独（画像を直接 AI へ送信）</option>
            </select>
          </div>
          <div class="field" id="ollama-model-field">
            <label for="ocr-model-select" id="ocr-model-label">${activeProvider === 'rapidocr' ? '文字起こし後の項目分析に使う Ollama テキストモデル（任意）' : 'Ollama に導入済みの VLM モデルから選択'}</label>
            <select id="ocr-model-select">${modelOptions.join('')}</select>
          </div>
          <div id="rapidocr-info-box" class="${activeProvider === 'rapidocr' ? '' : 'hidden'}" style="font-size:0.84rem;color:var(--muted);margin-bottom:10px;">
            RapidOCR 状態: <strong>${esc(ocrModels.rapidocr_detail || '未確認')}</strong>
            ${!ocrModels.rapidocr_ready ? '<div style="margin-top:4px;">※ 端末（Windows は管理者 PowerShell）で <code>otokuman-ctl --setup-rapidocr</code> を実行すると RapidOCR と軽量分析モデルを一括導入できます。</div>' : ''}
          </div>
          <div id="ocr-model-feedback" style="font-size:0.86rem;color:var(--primary);margin-bottom:8px;"></div>
          <div class="btn-group">
            <button type="submit" id="btn-ocr-save" class="btn btn-primary">設定を保存して即時反映</button>
            <button type="button" id="btn-ocr-refresh" class="btn btn-secondary">状態を再読込</button>
          </div>
        </form>
        <div style="margin-top:12px;padding-top:10px;border-top:1px solid var(--border);font-size:0.82rem;color:var(--muted);">
          <div><strong>おすすめセットアップ（高速文字起こし＋軽量 LLM 分析）:</strong> <code>otokuman-ctl --setup-rapidocr</code></div>
          <div style="margin-top:6px;"><strong>推奨 Ollama モデル一覧:</strong></div>
          ${(ocrModels.recommended_models || []).map((rm) => {
            const has = installedNames.has(rm.name);
            return `<div>・<code>${esc(rm.name)}</code> ${has ? '<span class="badge badge-available">導入済</span>' : '<span class="badge badge-closed">未導入</span>'} — ${esc(rm.note)}</div>`;
          }).join('')}
        </div>
      </div>

      <div class="card">
        <h2 style="margin-top:0;">Webhook 通知設定・テスト</h2>
        <p style="font-size:0.85rem;color:var(--muted);">
          通知時刻: 毎日 ${esc(state.meta ? state.meta.notify_time : '09:00')} JST ／ 通知日数: ${(state.meta && state.meta.notify_days_before ? state.meta.notify_days_before.join('・') : '30・7・3・1・0')}日前<br>
          ※ 入力した Webhook URL は DB（<code>app_data.db</code>）に保存されます。セキュリティ保護のため画面には一部マスキングして表示し、元の URL は再表示しません（環境変数が設定されている場合は環境変数が優先されます）。
        </p>
        ${dests.length === 0 ? '<p style="color:var(--muted);">送信先が構成されていません。</p>' : dests.map((d) => {
          const placeholder = d.type === 'googlechat'
            ? 'https://chat.googleapis.com/v1/spaces/.../messages?key=...&token=...'
            : (d.type === 'slack' ? 'https://hooks.slack.com/services/T.../B.../...' : 'https://...');
          const srcBadge = d.source === 'env'
            ? '<span class="badge badge-available">環境変数で設定済</span>'
            : (d.source === 'db' ? '<span class="badge badge-available">DB に保存済</span>' : '<span class="badge badge-closed">未設定</span>');
          return `
          <div class="log-item" style="flex-direction:column;align-items:stretch;gap:8px;">
            <div style="display:flex;justify-content:space-between;align-items:flex-start;flex-wrap:wrap;gap:8px;">
              <div>
                <div><strong>${esc(d.id)}</strong> <span class="badge badge-closed">${esc(d.type)}</span> ${d.enabled ? '<span class="badge badge-available">有効</span>' : '<span class="badge badge-closed">無効</span>'} ${srcBadge}</div>
                <div style="font-size:0.82rem;color:var(--muted);font-family:monospace;margin-top:2px;">現在値: ${esc(d.masked_url)} <span style="opacity:0.8;">(環境変数: ${esc(d.env)})</span></div>
                ${d.source === 'env' ? '<div style="font-size:0.78rem;color:var(--muted);">※ 環境変数が設定されているため、DB 保存値より環境変数が優先されます。</div>' : ''}
                <div style="font-size:0.82rem;color:var(--muted);">送信済: ${d.sent_count} / 再試行待: ${d.pending_count} / 失敗: ${d.failed_count}${d.last_error ? ' ・ 直近エラー: ' + esc(d.last_error) : ''}</div>
              </div>
              <div class="btn-group">
                <button class="btn btn-sm btn-secondary btn-notify-test" data-dest="${esc(d.id)}" ${!d.configured ? 'disabled' : ''}>テスト送信</button>
                ${d.failed_count > 0 || d.pending_count > 0 ? `<button class="btn btn-sm btn-warn btn-notify-retry" data-dest="${esc(d.id)}">失敗通知を再送</button>` : ''}
              </div>
            </div>
            <form class="notify-url-form" data-dest="${esc(d.id)}" style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;">
              <input type="password" class="notify-url-input" autocomplete="off" spellcheck="false" style="flex:1 1 260px;" placeholder="${esc(placeholder)}" aria-label="${esc(d.id)} の Webhook URL">
              <button type="submit" class="btn btn-sm btn-primary btn-notify-save">URL を保存</button>
              ${d.has_db_url ? `<button type="button" class="btn btn-sm btn-secondary btn-notify-clear" data-dest="${esc(d.id)}">保存済 URL を削除</button>` : ''}
            </form>
          </div>
          `;
        }).join('')}
      </div>

      <div class="card">
        <h2 style="margin-top:0;">セキュリティ設定（SSL / パスワードロック）</h2>

        <div style="margin-bottom:16px;padding-bottom:14px;border-bottom:1px solid var(--border);">
          <div style="display:flex;align-items:center;gap:8px;margin-bottom:6px;">
            <strong>パスワードロック（アプリ組み込み Basic 認証）</strong>
            ${secStatus.basic_lock && secStatus.basic_lock.enabled
              ? '<span class="badge badge-available">ロック有効</span>'
              : '<span class="badge badge-closed">無効</span>'}
          </div>
          <p style="font-size:0.84rem;color:var(--muted);margin-top:0;">
            有効にすると、Web 画面へのアクセス時にブラウザのユーザー名・パスワード入力ダイアログ（Basic 認証）を要求します。パスワードは PBKDF2-SHA256 でハッシュ化して DB に保存され、即時反映されます。
          </p>
          ${secStatus.basic_lock && secStatus.basic_lock.locked_by_config
            ? '<div style="font-size:0.84rem;color:var(--muted);">※ <code>config.yaml</code> の <code>auth.basic_password_hash</code> で固定されているため、変更は <code>config.yaml</code> から行ってください。</div>'
            : `
            <form id="sec-passwd-form" style="display:grid;gap:8px;max-width:460px;">
              <div class="form-row">
                <input id="sec-basic-user" value="${esc(secStatus.basic_lock ? secStatus.basic_lock.username : 'otokuman')}" placeholder="ユーザー名 (既定: otokuman)" autocomplete="username" required>
              </div>
              <div class="form-row">
                <input id="sec-basic-pass" type="password" placeholder="新しいパスワード（6文字以上）" autocomplete="new-password" minlength="6" required>
                <input id="sec-basic-pass2" type="password" placeholder="パスワード確認" autocomplete="new-password" minlength="6" required>
              </div>
              <div class="btn-group">
                <button type="submit" id="btn-sec-pass-save" class="btn btn-sm btn-primary">${secStatus.basic_lock && secStatus.basic_lock.enabled ? 'パスワードを変更' : 'パスワードロックを有効化'}</button>
              </div>
            </form>
            ${secStatus.basic_lock && secStatus.basic_lock.enabled ? `
            <form id="sec-passwd-disable-form" style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;margin-top:10px;max-width:460px;">
              <input id="sec-basic-cur-pass" type="password" placeholder="現在のパスワードを入力してロック解除" autocomplete="current-password" style="flex:1 1 220px;" required>
              <button type="submit" id="btn-sec-pass-disable" class="btn btn-sm btn-secondary">パスワードロックを解除</button>
            </form>
            <div style="font-size:0.78rem;color:var(--muted);margin-top:4px;">※ パスワードを忘れた場合は管理者が <code>otokuman.exe passwd --disable</code> で解除できます。</div>
            ` : ''}
          `}
        </div>

        <div>
          <div style="display:flex;align-items:center;gap:8px;margin-bottom:6px;">
            <strong>SSL / HTTPS 設定</strong>
            ${secStatus.tls && secStatus.tls.enabled
              ? (secStatus.tls.is_self_signed
                  ? '<span class="badge badge-available">HTTPS 有効（自己署名証明書）</span>'
                  : '<span class="badge badge-available">HTTPS 有効（カスタム証明書）</span>')
              : '<span class="badge badge-closed">HTTP（無効）</span>'}
          </div>
          <p style="font-size:0.84rem;color:var(--muted);margin-top:0;">
            SSL を有効にすると HTTPS で通信を暗号化します。証明書パスを空欄のまま有効化すると、<code>C:\\ProgramData\\otokuman\\certs\\selfsigned.crt</code> を自動生成して利用します。任意の証明書・秘密鍵ファイルを指定して差し替えることも可能です。
          </p>
          ${secStatus.tls && secStatus.tls.exists ? `
            <div style="font-size:0.8rem;color:var(--muted);font-family:monospace;margin-bottom:10px;">
              証明書: ${esc(secStatus.tls.cert_file)}<br>
              ${secStatus.tls.not_after ? '有効期限: ' + esc(secStatus.tls.not_after.slice(0, 10)) + ' (UTC)' : ''}
            </div>
          ` : ''}
          ${secStatus.tls_error ? `<div class="banner banner-danger" style="margin-bottom:8px;">${esc(secStatus.tls_error)}</div>` : ''}
          <form id="sec-tls-form" style="display:grid;gap:8px;max-width:560px;">
            <label style="display:flex;align-items:center;gap:8px;cursor:pointer;">
              <input type="checkbox" id="sec-tls-enabled" ${secStatus.tls && secStatus.tls.enabled ? 'checked' : ''} style="width:auto;">
              <span>SSL (HTTPS) を有効にする（反映にはサービス再起動が必要）</span>
            </label>
            <input id="sec-tls-cert" value="${esc(secStatus.tls_cert_cfg || '')}" placeholder="任意: カスタム証明書ファイルパス (空欄なら自己署名証明書を自動生成)">
            <input id="sec-tls-key" value="${esc(secStatus.tls_key_cfg || '')}" placeholder="任意: カスタム秘密鍵ファイルパス (空欄なら自己署名証明書を自動生成)">
            <div class="btn-group">
              <button type="submit" id="btn-sec-tls-save" class="btn btn-sm btn-primary">SSL 設定を保存</button>
              <button type="button" id="btn-sec-tls-regen" class="btn btn-sm btn-secondary">自己署名証明書を再生成</button>
            </div>
          </form>
          <div id="sec-tls-feedback" style="font-size:0.84rem;color:var(--primary);margin-top:8px;"></div>
        </div>
      </div>

      <div class="card">
        <h2 style="margin-top:0;">ジャンル管理</h2>
        <form id="cat-add-form" class="form-row" style="margin-bottom:12px;">
          <input id="cat-name" placeholder="新しいジャンル名" required>
          <button type="submit" class="btn btn-primary">追加</button>
        </form>
        <div id="cat-list">
          ${state.categories.map((c) => `
            <div class="log-item">
              <span>${esc(c.name)}</span>
              <button class="btn btn-sm btn-secondary btn-del-cat" data-cat-id="${c.id}">削除</button>
            </div>
          `).join('')}
        </div>
      </div>

      <div class="card" id="update-card">
        <h2 style="margin-top:0;">アップデート</h2>
        <div style="font-size:0.9rem;margin-bottom:12px;">
          <div>現在のバージョン: <strong>${esc(up ? up.current_version : (state.meta ? state.meta.version : '-'))}</strong></div>
          <div>最新版: <strong>${esc(up && up.latest_version ? up.latest_version : '未確認')}</strong></div>
          <div>自動適用: <strong>${state.meta && state.meta.update_auto_apply ? '有効（毎日 ' + esc(state.meta.update_apply_time) + ' JST / Stable のみ）' : '無効'}</strong></div>
          <div>チャンネル: <strong>${esc(state.meta ? state.meta.update_channel : 'stable')}</strong></div>
          ${up && up.last_check_at ? `<div>最終確認: ${esc(up.last_check_at.slice(0, 19).replace('T', ' '))}</div>` : ''}
          ${up && up.last_result ? `<div>直近の結果: ${esc(up.last_result)}</div>` : ''}
        </div>
        <div id="update-feedback" style="font-size:0.88rem;color:var(--primary);margin-bottom:10px;"></div>
        <div class="btn-group">
          <button id="btn-update-check" class="btn btn-secondary">今すぐ確認</button>
          ${up && up.update_available ? '<button id="btn-update-apply" class="btn btn-primary">今すぐ更新して再起動</button>' : ''}
        </div>
      </div>
    `;

    const providerSel = document.getElementById('ocr-provider-select');
    if (providerSel) {
      providerSel.addEventListener('change', () => {
        const isRapid = providerSel.value === 'rapidocr';
        const rapidBox = document.getElementById('rapidocr-info-box');
        const modelLbl = document.getElementById('ocr-model-label');
        const modelSel = document.getElementById('ocr-model-select');
        if (rapidBox) rapidBox.classList.toggle('hidden', !isRapid);
        if (modelLbl) {
          modelLbl.textContent = isRapid
            ? '文字起こし後の項目分析に使う Ollama テキストモデル（任意）'
            : 'Ollama に導入済みの VLM モデルから選択';
        }
        if (modelSel && modelSel.options.length > 0 && modelSel.options[0].value === '') {
          modelSel.options[0].textContent = isRapid
            ? '未設定（RapidOCR + ルール解析のみ・最速 1〜2秒）'
            : '未設定（OCR 無効・手動入力のみ）';
        }
      });
    }

    const ocrForm = document.getElementById('ocr-model-form');
    if (ocrForm) {
      ocrForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const saveBtn = document.getElementById('btn-ocr-save');
        const fb = document.getElementById('ocr-model-feedback');
        const chosenProvider = providerSel ? providerSel.value : 'ollama';
        const chosenModel = document.getElementById('ocr-model-select').value;
        saveBtn.disabled = true;
        saveBtn.textContent = '保存中...';
        try {
          const res = await apiFetch('/api/ocr/model', {
            method: 'PUT',
            body: JSON.stringify({ provider: chosenProvider, model: chosenModel })
          });
          const msg = res.provider === 'rapidocr'
            ? `OCR エンジンを RapidOCR (Python) に切り替えました（${res.ocr_detail}）`
            : (res.model ? `OCR モデルを ${res.model} に切り替えました（${res.ocr_detail}）` : 'OCR モデルを未設定（手動入力のみ）に変更しました');
          showToast(msg);
          await renderSettingsView();
          const newFb = document.getElementById('ocr-model-feedback');
          if (newFb) newFb.textContent = msg;
        } catch (err) {
          if (fb) fb.textContent = '保存エラー: ' + err.message;
          alert(err.message);
          saveBtn.disabled = false;
          saveBtn.textContent = '設定を保存して即時反映';
        }
      });
    }
    const ocrRefresh = document.getElementById('btn-ocr-refresh');
    if (ocrRefresh) {
      ocrRefresh.addEventListener('click', async () => {
        ocrRefresh.disabled = true;
        ocrRefresh.textContent = '取得中...';
        await renderSettingsView();
      });
    }

    document.querySelectorAll('.notify-url-form').forEach((form) => {
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const dest = form.getAttribute('data-dest');
        const input = form.querySelector('.notify-url-input');
        const btn = form.querySelector('.btn-notify-save');
        const val = input ? input.value.trim() : '';
        if (!val) {
          alert('Webhook URL を入力してください。');
          return;
        }
        btn.disabled = true;
        btn.textContent = '保存中...';
        try {
          const res = await apiFetch(`/api/notify/destinations/${encodeURIComponent(dest)}/url`, {
            method: 'PUT',
            body: JSON.stringify({ webhook_url: val })
          });
          showToast(res.message || `${dest} の Webhook URL を保存しました`);
          await renderSettingsView();
        } catch (err) {
          alert(err.message);
          btn.disabled = false;
          btn.textContent = 'URL を保存';
        }
      });
    });

    document.querySelectorAll('.btn-notify-clear').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const dest = btn.getAttribute('data-dest');
        if (!confirm(`${dest} に DB 保存されている Webhook URL を削除しますか？`)) return;
        btn.disabled = true;
        try {
          const res = await apiFetch(`/api/notify/destinations/${encodeURIComponent(dest)}/url`, {
            method: 'DELETE'
          });
          showToast(res.message || `${dest} の保存済み URL を削除しました`);
          await renderSettingsView();
        } catch (err) {
          alert(err.message);
          btn.disabled = false;
        }
      });
    });

    document.querySelectorAll('.btn-notify-test').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const dest = btn.getAttribute('data-dest');
        btn.disabled = true;
        try {
          await apiFetch('/api/notify/test', { method: 'POST', body: JSON.stringify({ destination_id: dest }) });
          showToast(`${dest} にテスト通知を送信しました`);
        } catch (err) { alert(err.message); }
        btn.disabled = false;
      });
    });

    document.querySelectorAll('.btn-notify-retry').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const dest = btn.getAttribute('data-dest');
        btn.disabled = true;
        try {
          const res = await apiFetch('/api/notify/retry', { method: 'POST', body: JSON.stringify({ destination_id: dest }) });
          showToast(res.message || '再送しました');
          await renderSettingsView();
        } catch (err) { alert(err.message); btn.disabled = false; }
      });
    });

    const secPassForm = document.getElementById('sec-passwd-form');
    if (secPassForm) {
      secPassForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const u = document.getElementById('sec-basic-user').value.trim();
        const p1 = document.getElementById('sec-basic-pass').value;
        const p2 = document.getElementById('sec-basic-pass2').value;
        if (p1 !== p2) {
          alert('確認用パスワードが一致しません。');
          return;
        }
        const btn = document.getElementById('btn-sec-pass-save');
        btn.disabled = true;
        try {
          const res = await apiFetch('/api/security/password', {
            method: 'PUT',
            body: JSON.stringify({ username: u, password: p1 })
          });
          showToast(res.message || 'パスワードロックを設定しました');
          await renderSettingsView();
        } catch (err) {
          alert(err.message);
          btn.disabled = false;
        }
      });
    }

    const secPassDisableForm = document.getElementById('sec-passwd-disable-form');
    if (secPassDisableForm) {
      secPassDisableForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const cur = document.getElementById('sec-basic-cur-pass').value;
        if (!confirm('パスワードロック（Basic 認証）を解除してよろしいですか？')) return;
        const btn = document.getElementById('btn-sec-pass-disable');
        btn.disabled = true;
        try {
          const res = await apiFetch('/api/security/password', {
            method: 'DELETE',
            body: JSON.stringify({ current_password: cur })
          });
          showToast(res.message || 'パスワードロックを解除しました');
          await renderSettingsView();
        } catch (err) {
          alert(err.message);
          btn.disabled = false;
        }
      });
    }

    const secTlsForm = document.getElementById('sec-tls-form');
    if (secTlsForm) {
      secTlsForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const enabled = document.getElementById('sec-tls-enabled').checked;
        const certFile = document.getElementById('sec-tls-cert').value.trim();
        const keyFile = document.getElementById('sec-tls-key').value.trim();
        const btn = document.getElementById('btn-sec-tls-save');
        const fb = document.getElementById('sec-tls-feedback');
        btn.disabled = true;
        try {
          const res = await apiFetch('/api/security/tls', {
            method: 'PUT',
            body: JSON.stringify({ enabled, cert_file: certFile, key_file: keyFile })
          });
          const msg = res.message || 'SSL 設定を保存しました。サービスを再起動してください。';
          showToast(msg);
          await renderSettingsView();
          const newFb = document.getElementById('sec-tls-feedback');
          if (newFb) newFb.textContent = msg;
        } catch (err) {
          if (fb) fb.textContent = '保存エラー: ' + err.message;
          alert(err.message);
          btn.disabled = false;
        }
      });
    }

    const btnTlsRegen = document.getElementById('btn-sec-tls-regen');
    if (btnTlsRegen) {
      btnTlsRegen.addEventListener('click', async () => {
        if (!confirm('自己署名 SSL 証明書を再生成しますか？（反映にはサービス再起動が必要です）')) return;
        btnTlsRegen.disabled = true;
        try {
          const res = await apiFetch('/api/security/tls/regenerate', { method: 'POST', body: '{}' });
          showToast(res.message || '自己署名証明書を再生成しました');
          await renderSettingsView();
        } catch (err) {
          alert(err.message);
          btnTlsRegen.disabled = false;
        }
      });
    }

    document.getElementById('cat-add-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const name = document.getElementById('cat-name').value.trim();
      if (!name) return;
      try {
        await apiFetch('/api/categories', { method: 'POST', body: JSON.stringify({ name, sort_order: (state.categories.length + 1) * 10 }) });
        showToast('ジャンルを追加しました');
        await renderSettingsView();
      } catch (err) { alert(err.message); }
    });

    document.querySelectorAll('.btn-del-cat').forEach((btn) => {
      btn.addEventListener('click', async () => {
        if (!confirm('このジャンルを削除しますか？（紐づく券は未設定になります）')) return;
        try {
          await apiFetch(`/api/categories/${btn.getAttribute('data-cat-id')}`, { method: 'DELETE' });
          showToast('ジャンルを削除しました');
          await renderSettingsView();
        } catch (err) { alert(err.message); }
      });
    });

    const btnCheck = document.getElementById('btn-update-check');
    const fbEl = document.getElementById('update-feedback');
    if (btnCheck) {
      btnCheck.addEventListener('click', async () => {
        btnCheck.disabled = true;
        btnCheck.textContent = '確認中...';
        if (fbEl) fbEl.textContent = 'GitHub Releases を確認しています...';
        try {
          const res = await apiFetch('/api/update/check', { method: 'POST', body: '{}' });
          const msg = res.update_available
            ? `新しいバージョン ${res.latest_version} が見つかりました。「今すぐ更新して再起動」から適用できます。`
            : `現在のバージョン (${res.current_version}) が最新です。`;
          showToast(msg);
          await renderSettingsView();
          const newFb = document.getElementById('update-feedback');
          if (newFb) newFb.textContent = msg;
        } catch (err) {
          if (fbEl) fbEl.textContent = '確認エラー: ' + err.message;
          alert(err.message);
          btnCheck.disabled = false;
          btnCheck.textContent = '今すぐ確認';
        }
      });
    }

    const btnApply = document.getElementById('btn-update-apply');
    if (btnApply) {
      btnApply.addEventListener('click', async () => {
        if (!confirm('バックアップを作成したうえで最新版へ更新し、サービスを再起動します。実行してよろしいですか？')) return;
        btnApply.disabled = true;
        btnApply.textContent = '更新適用中...';
        if (fbEl) fbEl.textContent = 'ダウンロード・署名検証・事前バックアップ・再起動を実行しています...';
        const waitAndReload = async () => {
          for (let i = 0; i < 45; i++) {
            await new Promise((r) => setTimeout(r, 2000));
            try {
              const hz = await fetch('/healthz', { cache: 'no-store' });
              if (hz.ok) {
                location.reload();
                return;
              }
            } catch (_) {}
          }
        };
        try {
          const res = await apiFetch('/api/update/apply', { method: 'POST', body: JSON.stringify({ confirm: true }) });
          showToast(res.message || '更新を開始しました。再起動完了後に自動再読み込みします。');
          await waitAndReload();
        } catch (err) {
          // If connection dropped because updater stopped the webapp service during swap, wait for restart
          if (err && (err.name === 'TypeError' || String(err.message).includes('Failed to fetch'))) {
            if (fbEl) fbEl.textContent = 'サービスを再起動しています。復旧後に自動で再読み込みします...';
            await waitAndReload();
            return;
          }
          if (fbEl) fbEl.textContent = '更新エラー: ' + err.message;
          alert(err.message);
          btnApply.disabled = false;
          btnApply.textContent = '今すぐ更新して再起動';
        }
      });
    }
  }

  // --- Bootstrap ---

  if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register('/sw.js').catch(() => {});
  }

  window.addEventListener('hashchange', route);
  window.addEventListener('DOMContentLoaded', async () => {
    await loadMeta();
    await route();
  });
})();
