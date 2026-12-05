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
    tiktok: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="2" width="20" height="20" rx="4" fill="#1E293B" stroke="#475569" stroke-width="1"/><path d="M16 8.2c-1.3-.3-2.3-1.3-2.6-2.6V5h-2.5v9.2c0 1.2-1 2.2-2.2 2.2s-2.2-1-2.2-2.2 1-2.2 2.2-2.2c.3 0 .5 0 .8.1V9.5c-.3 0-.5-.1-.8-.1-2.6 0-4.7 2.1-4.7 4.7S6.1 18.8 8.7 18.8s4.7-2.1 4.7-4.7V9.8c.8.6 1.8.9 2.9.9V8.2H16z" fill="#38BDF8"/></svg>'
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

  function createAvatar(entry, showAvatars, token) {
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
    if (/^https?:\/\//i.test(direct)) {
      imgSrc = direct;
    } else if ((plat === 'twitch' || plat === 'kick') && entry.user_name) {
      const q = new URLSearchParams();
      q.set('platform', plat);
      q.set('user', entry.user_name);
      if (entry.channel) q.set('channel', entry.channel);
      if (token) q.set('token', token);
      imgSrc = '/api/overlay/avatar?' + q.toString();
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
        return 'follow';
      case 'sub':
      case 'resub':
      case 'gift_sub':
      case 'giftsub':
      case 'gift_redemption':
      case 'sub_upgrade':
      case 'membership':
      case 'gift_membership':
        return 'sub';
      case 'cheer':
      case 'bits_powerup':
      case 'bits_badge_tier':
      case 'gift':
        return 'cheer';
      case 'super_chat':
      case 'superchat':
      case 'super_sticker':
      case 'supersticker':
      case 'charity_donation':
        return 'superchat';
      case 'raid':
      case 'announcement':
        return 'raid';
      case 'redemption':
        return 'redemption';
      case 'watch_streak':
        return 'streak';
      case 'like':
        return 'like';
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
    const evCat = (out === 'held_for_review' || out === 'moderation_event')
      ? 'moderation'
      : eventCategory(entry.kind);
    if (evCat) {
      cls += ' ev-' + evCat;
    }
    return cls;
  }

  window.TownCrierOverlay = {
    platformSVG: platformSVG,
    createPlatformBadge: createPlatformBadge,
    createAvatar: createAvatar,
    applyUserColor: applyUserColor,
    formatLikesCount: formatLikesCount,
    eventCategory: eventCategory,
    msgExtraClasses: msgExtraClasses
  };
})();
