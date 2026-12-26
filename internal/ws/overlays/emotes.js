(function() {
  const twitchEmoteCDN = 'https://static-cdn.jtvnw.net/emoticons/v2/';

  function normalizeEmoteURL(raw) {
    const u = (raw || '').trim();
    if (!u) return '';
    if (u.indexOf(twitchEmoteCDN) === 0) {
      return u.replace('/static/', '/default/');
    }
    return u;
  }

  function resolveEmoteURLs(sp, platform) {
    let base = normalizeEmoteURL(sp && sp.url);
    if (!base && sp && sp.id) {
      if (platform === 'twitch') {
        base = twitchEmoteCDN + encodeURIComponent(sp.id) + '/default/dark/2.0';
      } else if (platform === 'kick') {
        base = 'https://files.kick.com/emotes/' + encodeURIComponent(sp.id) + '/fullsize';
      }
    }
    if (!base) return { primary: '', fallback: '' };
    if (base.indexOf(twitchEmoteCDN) === 0 && /\/1\.0(\?.*)?$/.test(base)) {
      return {
        primary: base.replace(/\/1\.0(\?.*)?$/, '/2.0$1'),
        fallback: base
      };
    }
    if (base.indexOf(twitchEmoteCDN) === 0 && /\/2\.0(\?.*)?$/.test(base)) {
      return {
        primary: base,
        fallback: base.replace(/\/2\.0(\?.*)?$/, '/1.0$1')
      };
    }
    return { primary: base, fallback: '' };
  }

  function buildEmoteNode(sp, altText, platform) {
    const urls = resolveEmoteURLs(sp, platform);
    if (!urls.primary) {
      return document.createTextNode(altText);
    }
    const img = document.createElement('img');
    img.className = 'emote';
    img.alt = altText;
    img.title = altText;
    img.loading = 'lazy';
    img.decoding = 'async';
    let retriedFallback = false;
    img.onerror = function() {
      if (!retriedFallback && urls.fallback && urls.fallback !== img.src) {
        retriedFallback = true;
        img.src = urls.fallback;
        return;
      }
      const target = (img.parentNode && img.parentNode.classList && img.parentNode.classList.contains('cheermote'))
        ? img.parentNode
        : img;
      if (target.parentNode) {
        target.parentNode.replaceChild(document.createTextNode(altText), target);
      }
    };
    img.src = urls.primary;
    if (sp && sp.bits > 0) {
      const wrap = document.createElement('span');
      wrap.className = 'cheermote';
      wrap.appendChild(img);
      const lbl = document.createElement('span');
      lbl.className = 'cheermote-bits';
      lbl.textContent = String(sp.bits);
      if (sp.color && /^#[0-9a-fA-F]{3,8}$/.test(sp.color)) {
        lbl.style.color = sp.color;
      }
      wrap.appendChild(lbl);
      return wrap;
    }
    return img;
  }

  function renderTextWithEmotes(container, text, emotes, platform) {
    container.textContent = '';
    const str = text || '';
    if (!str) return;
    if (!Array.isArray(emotes) || emotes.length === 0) {
      container.textContent = str;
      return;
    }
    const runes = Array.from(str);
    const sorted = emotes.slice().sort(function(a, b) {
      return (a.start || 0) - (b.start || 0);
    });
    let pos = 0;
    for (let i = 0; i < sorted.length; i++) {
      const sp = sorted[i];
      if (!sp || typeof sp.start !== 'number' || typeof sp.end !== 'number') continue;
      if (sp.start < pos || sp.start >= runes.length || sp.end <= sp.start) continue;
      const end = Math.min(sp.end, runes.length);
      if (sp.start > pos) {
        container.appendChild(document.createTextNode(runes.slice(pos, sp.start).join('')));
      }
      const sliceText = runes.slice(sp.start, end).join('');
      container.appendChild(buildEmoteNode(sp, sp.name || sliceText, platform));
      pos = end;
    }
    if (pos < runes.length) {
      container.appendChild(document.createTextNode(runes.slice(pos).join('')));
    }
  }

  function renderTranslatedWithEmotes(container, translatedText, emotes, platform) {
    container.textContent = '';
    const str = translatedText || '';
    if (!str) return;
    if (!Array.isArray(emotes) || emotes.length === 0) {
      container.textContent = str;
      return;
    }
    const byName = Object.create(null);
    for (let i = 0; i < emotes.length; i++) {
      const sp = emotes[i];
      if (sp && sp.name && !Object.prototype.hasOwnProperty.call(byName, sp.name)) {
        byName[sp.name] = sp;
      }
    }
    if (Object.keys(byName).length === 0) {
      container.textContent = str;
      return;
    }
    const parts = str.split(/(\s+)/);
    for (let i = 0; i < parts.length; i++) {
      const part = parts[i];
      if (!part) continue;
      if (Object.prototype.hasOwnProperty.call(byName, part)) {
        container.appendChild(buildEmoteNode(byName[part], part, platform));
      } else {
        container.appendChild(document.createTextNode(part));
      }
    }
  }

  window.TownCrierEmotes = {
    normalizeEmoteURL: normalizeEmoteURL,
    resolveEmoteURLs: resolveEmoteURLs,
    buildEmoteNode: buildEmoteNode,
    renderTextWithEmotes: renderTextWithEmotes,
    renderTranslatedWithEmotes: renderTranslatedWithEmotes
  };

  const platformSVGs = {
    twitch: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="2" width="20" height="20" rx="4" fill="#9146FF"/><path d="M7 5L5 8v10h4v3l3-3h3l4-4V5H7zm10 8l-2 2h-3l-2 2v-2H7V7h10v6z" fill="#FFFFFF"/><rect x="11" y="9" width="1.8" height="4" fill="#FFFFFF"/><rect x="14" y="9" width="1.8" height="4" fill="#FFFFFF"/></svg>',
    youtube: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="4" width="20" height="16" rx="4" fill="#EF4444"/><polygon points="10,8 16.5,12 10,16" fill="#FFFFFF"/></svg>',
    kick: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="2" width="20" height="20" rx="4" fill="#0B0E0F" stroke="#53FC18" stroke-width="1.2"/><path d="M7.2 5.5h3.2v4.6h1.3v-1.7h1.4V6.8h3.7v3.4h-1.6v1.6h-1.6v1.8h1.6v1.6h1.6v3.3h-3.7v-1.6h-1.4v-1.7h-1.3v3.3H7.2V5.5z" fill="#53FC18"/></svg>',
    tiktok: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="2" width="20" height="20" rx="4" fill="#1E293B" stroke="#475569" stroke-width="1"/><path d="M16 8.2c-1.3-.3-2.3-1.3-2.6-2.6V5h-2.5v9.2c0 1.2-1 2.2-2.2 2.2s-2.2-1-2.2-2.2 1-2.2 2.2-2.2c.3 0 .5 0 .8.1V9.5c-.3 0-.5-.1-.8-.1-2.6 0-4.7 2.1-4.7 4.7S6.1 18.8 8.7 18.8s4.7-2.1 4.7-4.7V9.8c.8.6 1.8.9 2.9.9V8.2H16z" fill="#38BDF8"/></svg>',
    stt: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="2" width="20" height="20" rx="4" fill="#0284C7"/><rect x="9.5" y="4.5" width="5" height="8.5" rx="2.5" fill="#FFFFFF"/><path d="M7 11a5 5 0 0 0 10 0h1.8a6.8 6.8 0 0 1-5.9 6.7V19.5h2.6V21H8.5v-1.5h2.6v-1.8A6.8 6.8 0 0 1 5.2 11H7z" fill="#FFFFFF"/></svg>'
  };

  function platformSVG(platform) {
    const key = String(platform || '').toLowerCase();
    return platformSVGs[key] || '';
  }

  function createPlatformBadge(platform, isTTS) {
    const plat = String(platform || 'chat').toLowerCase();
    const iconSpan = document.createElement('span');
    iconSpan.className = (isTTS ? 'badge-icon ' : 'plat-icon ') + plat;
    const svg = platformSVG(plat);
    if (svg) {
      iconSpan.innerHTML = svg;
      iconSpan.title = plat.toUpperCase();
    }
    const tagSpan = document.createElement('span');
    tagSpan.className = (isTTS ? 'badge ' : 'plat ') + plat;
    tagSpan.textContent = isTTS ? plat.toUpperCase() : plat;
    return { iconEl: iconSpan, tagEl: tagSpan };
  }

  const avatarPalette = ['#38BDF8', '#9146FF', '#F43F5E', '#10B981', '#F59E0B', '#EC4899', '#6366F1', '#14B8A6'];
  function avatarFallbackColor(name) {
    const str = String(name || 'C');
    let h = 0;
    for (let i = 0; i < str.length; i++) {
      h = ((h << 5) - h) + str.charCodeAt(i);
      h |= 0;
    }
    return avatarPalette[Math.abs(h) % avatarPalette.length];
  }

  function createAvatar(entry, showAvatars) {
    const wrap = document.createElement('span');
    const plat = String((entry && entry.platform) || 'chat').toLowerCase();
    const name = String((entry && (entry.display_name || entry.user_name)) || 'C').trim() || 'C';
    wrap.className = 'avatar ' + plat;
    wrap.style.backgroundColor = avatarFallbackColor(name);

    const mono = document.createElement('span');
    mono.className = 'avatar-initial';
    mono.textContent = Array.from(name)[0].toUpperCase();
    wrap.appendChild(mono);

    if (!showAvatars || !entry) {
      return wrap;
    }

    let imgSrc = '';
    const direct = String(entry.avatar_url || '').trim();
    const isSupportedPlat = plat === 'twitch' || plat === 'kick' || plat === 'youtube' || plat === 'tiktok';
    if (direct.startsWith('/api/overlay/avatar')) {
      try {
        const u = new URL(direct, window.location.origin);
        if (!u.searchParams.has('size')) {
          u.searchParams.set('size', 'thumb');
        }
        imgSrc = u.pathname + u.search;
      } catch (_) {
        imgSrc = direct;
      }
    } else if (isSupportedPlat && entry.user_name && (direct !== '' || plat === 'twitch' || plat === 'kick')) {
      const q = new URLSearchParams();
      q.set('platform', plat);
      q.set('user', entry.user_name);
      q.set('size', 'thumb');
      if (entry.channel) q.set('channel', entry.channel);
      imgSrc = '/api/overlay/avatar?' + q.toString();
    } else if (/^https?:\/\//i.test(direct)) {
      imgSrc = direct;
    }

    if (imgSrc) {
      const img = document.createElement('img');
      img.className = 'avatar-img';
      img.alt = '';
      img.loading = 'lazy';
      img.decoding = 'async';
      img.referrerPolicy = 'no-referrer';
      img.onload = function() {
        wrap.classList.add('has-img');
      };
      img.onerror = function() {
        img.style.display = 'none';
      };
      img.src = imgSrc;
      wrap.appendChild(img);
    }
    return wrap;
  }

  function applyUserColor(el, userColor) {
    if (!el) return;
    const c = String(userColor || '').trim();
    if (/^#[0-9a-fA-F]{6}$/.test(c)) {
      el.style.setProperty('--user-color', c);
      el.classList.add('has-user-color');
    } else {
      el.style.removeProperty('--user-color');
      el.classList.remove('has-user-color');
    }
  }

  function formatLikesCount(n) {
    const val = Math.max(0, Math.floor(Number(n) || 0));
    if (val >= 1000000) {
      return (val / 1000000).toFixed(1).replace(/\.0$/, '') + 'M';
    }
    if (val >= 10000) {
      return (val / 1000).toFixed(1).replace(/\.0$/, '') + 'K';
    }
    return val.toLocaleString();
  }

  function eventCategory(kind) {
    switch (String(kind || '').trim().toLowerCase()) {
      case 'follow':
      case 'share':
      case 'like':
      case 'watch_streak':
      case 'sub':
      case 'resub':
      case 'gift_sub':
      case 'giftsub':
      case 'gift_redemption':
      case 'sub_upgrade':
      case 'membership':
      case 'gift_membership':
      case 'cheer':
      case 'bits_powerup':
      case 'bits_badge_tier':
      case 'gift':
      case 'super_chat':
      case 'superchat':
      case 'super_sticker':
      case 'supersticker':
      case 'charity_donation':
      case 'raid':
        return 'positive';
      case 'redemption':
      case 'held_for_review':
        return 'actionable';
      case 'moderation':
        return 'moderation';
      default:
        return '';
    }
  }

  function msgExtraClasses(entry) {
    if (!entry) return '';
    let cls = '';
    const plat = String(entry.platform || '').trim().toLowerCase();
    if (plat === 'twitch' || plat === 'youtube' || plat === 'kick' || plat === 'tiktok') {
      cls += ' plat-' + plat;
    }
    const out = String(entry.outcome || '').trim().toLowerCase();
    const evCat = out === 'held_for_review'
      ? 'actionable'
      : (out === 'moderation_event' ? 'moderation' : eventCategory(entry.kind));
    if (evCat) {
      cls += ' ev-' + evCat;
    }
    return cls;
  }

  function chatGroupKey(entry) {
    if (!entry || entry.is_paid_or_event) return '';
    const out = String(entry.outcome || '').trim().toLowerCase();
    if (out === 'held_for_review' || out === 'moderation_event') return '';
    const kind = String(entry.kind || '').trim().toLowerCase();
    if (kind && kind !== 'message' && kind !== 'chat') return '';
    const plat = String(entry.platform || '').trim().toLowerCase();
    const uid = String(entry.user_id || '').trim();
    if (uid) return plat + ':id:' + uid;
    const uname = String(entry.user_name || entry.username || '').trim().toLowerCase();
    if (uname) return plat + ':u:' + uname;
    const dname = String(entry.display_name || '').trim().toLowerCase();
    if (dname) return plat + ':d:' + dname;
    return '';
  }

  function buildChatStatus(entry, isLike, outcomeIconFn) {
    const st = document.createElement('span');
    st.className = 'status';
    if (isLike) {
      st.textContent = '❤️';
    } else if (entry.outcome === 'stt' || String(entry.kind || '').toLowerCase() === 'stt') {
      st.textContent = '🎙️';
    } else if (typeof outcomeIconFn === 'function') {
      st.textContent = outcomeIconFn(entry.outcome, entry.spoken);
    } else if (entry.spoken || entry.outcome === 'spoken') {
      st.textContent = '🗣️';
    } else if (entry.outcome === 'queued') {
      st.textContent = '⏳';
    }
    return st;
  }

  function parseActionMessage(entry) {
    let raw = String(entry.raw_text || entry.spoken_text || entry.text || '');
    let isAction = !!entry.is_action;
    let emotes = entry.emotes;
    const prefix = '\x01ACTION ';
    if (raw.startsWith(prefix)) {
      isAction = true;
      raw = raw.slice(prefix.length);
      if (raw.endsWith('\x01')) {
        raw = raw.slice(0, -1);
      }
      if (Array.isArray(emotes) && emotes.length > 0) {
        const prefixRunes = Array.from(prefix).length;
        const maxRunes = Array.from(raw).length;
        const shifted = [];
        for (let i = 0; i < emotes.length; i++) {
          const sp = Object.assign({}, emotes[i]);
          sp.start = (typeof sp.start === 'number' ? sp.start : 0) - prefixRunes;
          sp.end = (typeof sp.end === 'number' ? sp.end : 0) - prefixRunes;
          if (sp.start >= 0 && sp.end > sp.start && sp.end <= maxRunes) {
            shifted.push(sp);
          }
        }
        emotes = shifted;
      }
    }
    return { text: raw, isAction: isAction, emotes: emotes };
  }

  function buildChatHead(entry, isLike, isAction, plat, showUserAvatars) {
    const head = document.createElement('span');
    head.className = 'msg-head';
    const badges = createPlatformBadge(plat, false);
    head.appendChild(badges.iconEl);
    head.appendChild(badges.tagEl);
    const isSTT = String(entry.kind || '').toLowerCase() === 'stt' || String(entry.outcome || '').toLowerCase() === 'stt';
    const rawName = String(entry.display_name || entry.user_name || entry.username || '').trim();
    if (isSTT && !rawName) {
      return head;
    }
    head.appendChild(createAvatar(entry, showUserAvatars));
    const user = document.createElement('span');
    user.className = 'user ' + plat;
    const baseName = rawName || 'Chat';
    user.dataset.baseName = baseName;
    user.dataset.isLike = isLike ? '1' : '0';
    user.textContent = baseName + (isLike || isAction ? '' : ':');
    applyUserColor(user, entry.user_color);
    head.appendChild(user);
    return head;
  }

  function syncChatHeadPunctuation(head, isAction) {
    if (!head) return;
    const user = head.querySelector('.user');
    if (!user) return;
    const baseName = user.dataset.baseName || 'Chat';
    const isLike = user.dataset.isLike === '1';
    user.textContent = baseName + (isLike || isAction ? '' : ':');
  }

  function buildChatBody(entry, parsedAction, plat, parentEl) {
    const rawText = parsedAction.text;
    const emotes = parsedAction.emotes;
    const hasTrans = !!(entry.translated_text && entry.translated_text !== rawText);
    const txt = document.createElement('span');
    txt.className = parsedAction.isAction ? 'text msg-action' : 'text';
    if (hasTrans) {
      window.TownCrierEmotes.renderTranslatedWithEmotes(txt, entry.translated_text, emotes, plat);
    } else {
      window.TownCrierEmotes.renderTextWithEmotes(txt, rawText, emotes, plat);
    }
    parentEl.appendChild(txt);
    if (hasTrans && rawText) {
      const tr = document.createElement('span');
      tr.className = 'trans';
      const trBody = document.createElement('span');
      if (parsedAction.isAction) {
        trBody.className = 'msg-action';
      }
      window.TownCrierEmotes.renderTextWithEmotes(trBody, rawText, emotes, plat);
      tr.appendChild(document.createTextNode('🌐 '));
      tr.appendChild(trBody);
      parentEl.appendChild(tr);
    }
  }

  function promoteHeadInCard(card, removedLine) {
    if (!card || !removedLine) return;
    const head = removedLine.querySelector('.msg-head');
    if (!head) return;
    const lines = card.querySelectorAll('.msg-line');
    for (let i = 0; i < lines.length; i++) {
      const candidate = lines[i];
      if (candidate === removedLine) continue;
      candidate.classList.remove('cont');
      syncChatHeadPunctuation(head, candidate.dataset.isAction === '1');
      const st = candidate.querySelector('.status');
      if (st && st.nextSibling) {
        candidate.insertBefore(head, st.nextSibling);
      } else {
        candidate.appendChild(head);
      }
      break;
    }
  }

  function cancelRowFade(row) {
    if (!row) return;
    if (typeof row._tcCancelFade === 'function') {
      const fn = row._tcCancelFade;
      row._tcCancelFade = null;
      fn();
    }
  }

  function removeGroupedLine(card, line) {
    if (!card || !line) return;
    cancelRowFade(line);
    promoteHeadInCard(card, line);
    if (line.parentNode === card) {
      card.removeChild(line);
    }
    if (card.querySelectorAll('.msg-line').length === 0 && card.parentNode) {
      card.parentNode.removeChild(card);
    }
  }

  function trimChatFeed(feed, maxRows, scrollDirection) {
    if (!feed || maxRows <= 0) return;
    let total = feed.querySelectorAll('.msg-line, .msg:not(.msg-grouped)').length;
    while (total > maxRows) {
      const victimCard = scrollDirection === 'down' ? feed.lastElementChild : feed.firstElementChild;
      if (!victimCard) break;
      if (victimCard.classList.contains('msg-grouped')) {
        const lines = victimCard.querySelectorAll('.msg-line');
        if (lines.length > 1) {
          const victimLine = scrollDirection === 'down' ? lines[lines.length - 1] : lines[0];
          removeGroupedLine(victimCard, victimLine);
          total--;
          continue;
        }
        lines.forEach(cancelRowFade);
      } else {
        cancelRowFade(victimCard);
      }
      if (victimCard.parentNode === feed) {
        feed.removeChild(victimCard);
      }
      total--;
    }
  }

  function stampModerationMeta(el, meta) {
    el.dataset.platform = meta.platform;
    el.dataset.kind = meta.kind;
    el.dataset.sessionId = meta.sessionId;
    el.dataset.createdAtMs = meta.createdAtMs;
    el.dataset.userId = meta.userId;
    el.dataset.userName = meta.userName;
  }

  function cancelFadeTimers(timers, cancelFade) {
    if (!timers) return;
    if (timers.fade !== null && cancelFade) {
      cancelFade(timers.fade);
    }
    if (timers.remove !== null && cancelFade) {
      cancelFade(timers.remove);
    }
    timers.fade = null;
    timers.remove = null;
  }

  function appendChatMessage(opts) {
    if (!opts || !opts.feed || !opts.entry) return;
    const feed = opts.feed;
    const entry = opts.entry;
    if (entry.id && feed.querySelector('[data-id="' + CSS.escape(entry.id) + '"]')) {
      return;
    }
    const remMs = typeof opts.remMs === 'number' ? opts.remMs : -1;
    if (remMs === 0) return;
    const normKind = String(entry.kind || 'message').trim().toLowerCase() || 'message';
    if (normKind === 'moderation' || isModeratedOutcome(entry.outcome)) {
      return;
    }
    const maxRows = typeof opts.maxRows === 'number' && opts.maxRows > 0 ? opts.maxRows : 25;
    const scrollDirection = opts.scrollDirection === 'down' ? 'down' : 'up';
    const isLike = normKind === 'like';
    const parsedAction = parseActionMessage(entry);
    const isAction = parsedAction.isAction;
    const plat = String(entry.platform || 'chat').trim().toLowerCase() || 'chat';
    const groupKey = opts.groupMessages ? chatGroupKey(entry) : '';
    const scheduleFade = typeof opts.scheduleFade === 'function' ? opts.scheduleFade : null;
    const cancelFade = typeof opts.cancelFade === 'function' ? opts.cancelFade : null;
    const fullFadeMs = typeof opts.fullFadeMs === 'number' && opts.fullFadeMs > 0 ? opts.fullFadeMs : remMs;
    const parsedCreatedMs = entry.created_at ? Date.parse(entry.created_at) : NaN;
    const modMeta = {
      platform: plat,
      kind: normKind,
      sessionId: String(Number(entry.session_id || 0) || 0),
      createdAtMs: Number.isFinite(parsedCreatedMs) && parsedCreatedMs > 0 ? String(Math.floor(parsedCreatedMs)) : '0',
      userId: String(entry.user_id || '').trim(),
      userName: String(entry.user_name || entry.username || '').trim().replace(/^@+/, '').toLowerCase()
    };

    if (!groupKey) {
      const div = document.createElement('div');
      div.className = 'msg' + (entry.is_paid_or_event ? ' paid' : '') + (isLike ? ' like' : '') + msgExtraClasses(entry);
      div.dataset.id = entry.id || '';
      stampModerationMeta(div, modMeta);
      div.appendChild(buildChatStatus(entry, isLike, opts.outcomeIcon));
      const head = buildChatHead(entry, isLike, isAction, plat, !!opts.showUserAvatars);
      while (head.firstChild) {
        div.appendChild(head.firstChild);
      }
      buildChatBody(entry, parsedAction, plat, div);
      if (remMs > 0 && scheduleFade) {
        const rowTimers = { fade: null, remove: null };
        const clearTimers = function() { cancelFadeTimers(rowTimers, cancelFade); };
        const armRowFade = function(delayMs) {
          clearTimers();
          div.classList.remove('fading');
          rowTimers.fade = scheduleFade(function() {
            rowTimers.fade = null;
            if (!div.parentNode) return;
            div.classList.add('fading');
            rowTimers.remove = scheduleFade(function() {
              rowTimers.remove = null;
              if (div.parentNode) div.parentNode.removeChild(div);
            }, 350);
          }, delayMs);
        };
        div._tcCancelFade = clearTimers;
        div._tcRescheduleFade = function() {
          if (div.parentNode) {
            armRowFade(fullFadeMs > 0 ? fullFadeMs : remMs);
          }
        };
        armRowFade(remMs);
      }
      if (scrollDirection === 'down') {
        feed.insertBefore(div, feed.firstChild);
      } else {
        feed.appendChild(div);
      }
      trimChatFeed(feed, maxRows, scrollDirection);
      return;
    }

    const edge = scrollDirection === 'down' ? feed.firstElementChild : feed.lastElementChild;
    const canMerge = !!(edge && edge.classList.contains('msg-grouped') && !edge.classList.contains('fading') && edge.dataset.groupKey === groupKey);

    const line = document.createElement('div');
    line.className = 'msg-line';
    line.dataset.id = entry.id || '';
    stampModerationMeta(line, modMeta);
    line.dataset.isAction = isAction ? '1' : '0';
    const st = buildChatStatus(entry, isLike, opts.outcomeIcon);
    line.appendChild(st);

    let card = edge;
    if (canMerge) {
      if (scrollDirection === 'down') {
        const prevTop = edge.querySelector('.msg-line');
        const prevHead = prevTop ? prevTop.querySelector('.msg-head') : null;
        if (prevHead) {
          syncChatHeadPunctuation(prevHead, isAction);
          line.appendChild(prevHead);
          prevTop.classList.add('cont');
        } else {
          line.appendChild(buildChatHead(entry, isLike, isAction, plat, !!opts.showUserAvatars));
        }
        buildChatBody(entry, parsedAction, plat, line);
        edge.insertBefore(line, edge.firstChild);
      } else {
        line.classList.add('cont');
        buildChatBody(entry, parsedAction, plat, line);
        edge.appendChild(line);
      }
    } else {
      card = document.createElement('div');
      card.className = 'msg' + msgExtraClasses(entry) + ' msg-grouped';
      card.dataset.groupKey = groupKey;
      line.appendChild(buildChatHead(entry, isLike, isAction, plat, !!opts.showUserAvatars));
      buildChatBody(entry, parsedAction, plat, line);
      card.appendChild(line);
      if (scrollDirection === 'down') {
        feed.insertBefore(card, feed.firstChild);
      } else {
        feed.appendChild(card);
      }
    }

    if (remMs > 0 && scheduleFade) {
      const targetCard = card;
      const lineTimers = { fade: null, remove: null };
      line._tcCancelFade = function() { cancelFadeTimers(lineTimers, cancelFade); };
      lineTimers.fade = scheduleFade(function() {
        lineTimers.fade = null;
        if (line.parentNode !== targetCard) return;
        const activeLines = targetCard.querySelectorAll('.msg-line:not(.fading)').length;
        if (activeLines <= 1) {
          targetCard.classList.add('fading');
          lineTimers.remove = scheduleFade(function() {
            lineTimers.remove = null;
            if (line.parentNode !== targetCard) return;
            if (targetCard.parentNode) targetCard.parentNode.removeChild(targetCard);
          }, 350);
        } else {
          line.classList.add('fading');
          lineTimers.remove = scheduleFade(function() {
            lineTimers.remove = null;
            if (line.parentNode !== targetCard) return;
            removeGroupedLine(targetCard, line);
          }, 350);
        }
      }, remMs);
    }

    trimChatFeed(feed, maxRows, scrollDirection);
  }

  function updateChatMessage(feed, eventId, content) {
    if (!feed || !eventId || !content) return false;
    const row = feed.querySelector('[data-id="' + CSS.escape(eventId) + '"]');
    if (!row) return false;
    const oldTexts = row.querySelectorAll(':scope > .text, :scope > .trans');
    for (let i = 0; i < oldTexts.length; i++) {
      row.removeChild(oldTexts[i]);
    }
    let plat = 'stt';
    const platEl = row.querySelector('.plat');
    if (platEl && platEl.classList) {
      const classes = platEl.classList;
      for (let i = 0; i < classes.length; i++) {
        if (classes[i] !== 'plat') {
          plat = classes[i];
          break;
        }
      }
    }
    const syntheticEntry = {
      raw_text: content.raw_text || '',
      translated_text: content.translated_text || '',
      emotes: []
    };
    const parsedAction = parseActionMessage(syntheticEntry);
    buildChatBody(syntheticEntry, parsedAction, plat, row);
    if (typeof row._tcRescheduleFade === 'function') {
      row._tcRescheduleFade();
    }
    return true;
  }

  function removeChatRow(row) {
    if (!row) return;
    cancelRowFade(row);
    if (row.classList && row.classList.contains('msg-line') && row.parentNode && row.parentNode.classList && row.parentNode.classList.contains('msg-grouped')) {
      removeGroupedLine(row.parentNode, row);
      return;
    }
    if (row.parentNode) {
      row.parentNode.removeChild(row);
    }
  }

  function removeChatMessage(feed, eventId, platform) {
    const id = String(eventId || '').trim();
    if (!feed || !id) return false;
    const plat = String(platform || '').trim().toLowerCase();
    const rows = Array.from(feed.querySelectorAll('[data-id="' + CSS.escape(id) + '"]'));
    let removed = false;
    rows.forEach(function(row) {
      if (plat && String((row.dataset && row.dataset.platform) || '').toLowerCase() !== plat) return;
      removeChatRow(row);
      removed = true;
    });
    return removed;
  }

  function rowMatchesSession(row, sessionId, sinceUnixMs, untilUnixMs) {
    const targetSID = Number(sessionId || 0);
    const rowSID = Number((row && row.dataset && row.dataset.sessionId) || 0);
    const sinceMs = Number(sinceUnixMs || 0);
    const untilMs = Number(untilUnixMs || 0);
    const rowCreatedMs = Number((row && row.dataset && row.dataset.createdAtMs) || 0);
    if (untilMs > 0 && rowCreatedMs > 0 && rowCreatedMs > untilMs) {
      return false;
    }
    if (targetSID > 0) {
      return rowSID === targetSID || (sinceMs > 0 && rowSID === 0 && (rowCreatedMs === 0 || rowCreatedMs >= sinceMs));
    }
    if (sinceMs > 0) {
      return rowSID === 0 && (rowCreatedMs === 0 || rowCreatedMs >= sinceMs);
    }
    return false;
  }

  function isModeratedOutcome(outcome) {
    const out = String(outcome || '').trim().toLowerCase();
    return out === 'dropped_moderation' || out === 'held_for_review' || out === 'moderation_event';
  }

  function removeMatchingModerationRows(feed, platform, sessionId, sinceUnixMs, untilUnixMs, predicate) {
    if (!feed) return 0;
    const plat = String(platform || '').trim().toLowerCase();
    if (!plat) return 0;
    let removed = 0;
    const rows = Array.from(feed.querySelectorAll('.msg-line, .msg:not(.msg-grouped)'));
    rows.forEach(function(row) {
      if (String(row.dataset.platform || '').toLowerCase() !== plat) return;
      if (String(row.dataset.kind || 'message').toLowerCase() !== 'message') return;
      if (!rowMatchesSession(row, sessionId, sinceUnixMs, untilUnixMs)) return;
      if (predicate && !predicate(row)) return;
      removeChatRow(row);
      removed++;
    });
    return removed;
  }

  function removeChatUser(feed, platform, targetUserId, targetUserName, sessionId, sinceUnixMs, untilUnixMs) {
    const cleanId = String(targetUserId || '').trim();
    const cleanName = String(targetUserName || '').trim().replace(/^@+/, '').toLowerCase();
    if (!cleanId && !cleanName) return 0;
    return removeMatchingModerationRows(feed, platform, sessionId, sinceUnixMs, untilUnixMs, function(row) {
      const uid = String(row.dataset.userId || '').trim();
      const uname = String(row.dataset.userName || '').trim().replace(/^@+/, '').toLowerCase();
      if (cleanId && cleanName) {
        return (uid !== '' && uid === cleanId) || (uid === '' && uname === cleanName);
      }
      if (cleanId) {
        return uid === cleanId;
      }
      return uname === cleanName;
    });
  }

  function clearChatPlatform(feed, platform, sessionId, sinceUnixMs, untilUnixMs) {
    return removeMatchingModerationRows(feed, platform, sessionId, sinceUnixMs, untilUnixMs, null);
  }

  function handleChatModerationEvent(feed, ev) {
    if (!ev) return false;
    if (ev.kind === 'outcome' && ev.event_id && ev.update) {
      if (isModeratedOutcome(ev.update.outcome)) {
        removeChatMessage(feed, ev.event_id);
        return true;
      }
      return false;
    }
    if (ev.kind === 'moderation' && ev.moderation) {
      const mod = ev.moderation;
      const act = String(mod.action || '').trim().toLowerCase();
      if (act === 'delete_message') {
        removeChatMessage(feed, mod.target_message_id, mod.platform);
      } else if (act === 'ban_user') {
        removeChatUser(feed, mod.platform, mod.target_user_id, mod.target_user_name, mod.session_id, mod.since_unix_ms, mod.until_unix_ms);
      } else if (act === 'clear_chat') {
        clearChatPlatform(feed, mod.platform, mod.session_id, mod.since_unix_ms, mod.until_unix_ms);
      }
      return true;
    }
    return false;
  }

  function createLikeTickerController(opts) {
    const el = opts && opts.el;
    const hideDelayMs = (opts && typeof opts.hideDelayMs === 'number' && opts.hideDelayMs > 0) ? opts.hideDelayMs : 5000;
    const getShowUserAvatars = (opts && typeof opts.getShowUserAvatars === 'function') ? opts.getShowUserAvatars : function() { return false; };
    let hideTimer = null;
    let collapseTimer = null;
    let pulseTimer = null;

    function clearTimers() {
      if (hideTimer) {
        clearTimeout(hideTimer);
        hideTimer = null;
      }
      if (collapseTimer) {
        clearTimeout(collapseTimer);
        collapseTimer = null;
      }
      if (pulseTimer) {
        clearTimeout(pulseTimer);
        pulseTimer = null;
      }
    }

    function clear() {
      clearTimers();
      if (!el) return;
      el.classList.remove('visible', 'fading');
      el.textContent = '';
    }

    function show(ev) {
      if (!el || !ev) return;
      const alreadyShown = el.classList.contains('visible');
      const wasVisible = alreadyShown && !el.classList.contains('fading');
      clearTimers();

      const plat = String(ev.platform || 'tiktok').toLowerCase().replace(/[^a-z0-9_-]/g, '') || 'tiktok';
      const displayName = String(ev.display_name || ev.user_name || 'Viewer').trim() || 'Viewer';
      const count = Math.max(0, Number(ev.count || 0));
      const text = String(ev.text || (count > 1 ? 'liked the stream (×' + count + ')' : 'liked the stream'));

      el.textContent = '';
      const badges = createPlatformBadge(plat, false);
      el.appendChild(badges.iconEl);
      el.appendChild(badges.tagEl);
      el.appendChild(createAvatar(ev, !!getShowUserAvatars()));

      const userEl = document.createElement('span');
      userEl.className = 'user ' + plat;
      userEl.textContent = displayName;
      applyUserColor(userEl, ev.user_color);
      el.appendChild(userEl);

      const textEl = document.createElement('span');
      textEl.className = 'like-ticker-text';
      textEl.textContent = text;
      el.appendChild(textEl);

      const statusEl = document.createElement('span');
      statusEl.className = 'status';
      statusEl.textContent = '❤️';
      el.appendChild(statusEl);

      if (!alreadyShown) {
        el.classList.add('visible', 'fading');
        void el.offsetWidth;
        el.classList.remove('fading');
      } else {
        el.classList.remove('fading');
      }

      if (wasVisible) {
        statusEl.classList.add('pulse');
        pulseTimer = setTimeout(function() {
          pulseTimer = null;
          statusEl.classList.remove('pulse');
        }, 240);
      }

      hideTimer = setTimeout(function() {
        hideTimer = null;
        el.classList.add('fading');
        collapseTimer = setTimeout(function() {
          collapseTimer = null;
          el.classList.remove('visible', 'fading');
          el.textContent = '';
        }, 300);
      }, hideDelayMs);
    }

    return {
      show: show,
      clear: clear
    };
  }

  window.TownCrierOverlay = {
    platformSVG: platformSVG,
    createPlatformBadge: createPlatformBadge,
    createAvatar: createAvatar,
    applyUserColor: applyUserColor,
    formatLikesCount: formatLikesCount,
    eventCategory: eventCategory,
    msgExtraClasses: msgExtraClasses,
    chatGroupKey: chatGroupKey,
    appendChatMessage: appendChatMessage,
    updateChatMessage: updateChatMessage,
    removeChatMessage: removeChatMessage,
    removeChatUser: removeChatUser,
    clearChatPlatform: clearChatPlatform,
    handleChatModerationEvent: handleChatModerationEvent,
    createLikeTickerController: createLikeTickerController
  };
})();
