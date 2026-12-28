(function(global) {
  'use strict';

  function parsePluginUUID(pathname) {
    const m = /^\/plugins\/([^/]+)(?:\/t\/[^/]+)?(?:\/|$)/.exec(String(pathname || ''));
    return m ? decodeURIComponent(m[1]) : '';
  }

  function parsePathPluginToken(pathname) {
    const m = /^\/plugins\/[^/]+\/t\/([^/]+)(?:\/|$)/.exec(String(pathname || ''));
    return m ? decodeURIComponent(m[1]) : '';
  }

  function ensureStyleTag(id) {
    let el = document.getElementById(id);
    if (!el) {
      el = document.createElement('style');
      el.id = id;
      (document.head || document.documentElement).appendChild(el);
    }
    return el;
  }

  function applyStyleAndTheme(styleObj, hostTheme) {
    const style = styleObj || {};
    const useHost = !!style.use_host_theme;
    const root = document.documentElement;
    if (root) {
      if (useHost) {
        root.setAttribute('data-tc-host-theme', '1');
      } else {
        root.removeAttribute('data-tc-host-theme');
      }
    }

    const themeTag = ensureStyleTag('tc-host-theme-vars');
    if (hostTheme && typeof hostTheme === 'object') {
      const lines = [':root {'];
      Object.keys(hostTheme).forEach(function(k) {
        if (/^--[A-Za-z0-9_-]+$/.test(k) && typeof hostTheme[k] === 'string') {
          lines.push('  ' + k + ': ' + hostTheme[k] + ';');
        }
      });
      lines.push('}');
      themeTag.textContent = lines.join('\n');
    } else {
      themeTag.textContent = '';
    }

    const customTag = ensureStyleTag('tc-plugin-custom-css');
    let borderTag = document.getElementById('tc-plugin-border-override');
    if (!borderTag) {
      borderTag = document.createElement('style');
      borderTag.id = 'tc-plugin-border-override';
      if (customTag.parentNode) {
        customTag.parentNode.insertBefore(borderTag, customTag);
      } else {
        (document.head || document.documentElement).appendChild(borderTag);
      }
    }
    if (style.hide_card_borders) {
      borderTag.textContent = [
        ':root { --tc-border: transparent !important; --tc-border-width: 0px !important; --tc-shadow: none !important; }',
        '.card, .msg, .panel, .widget, [class*="card"] { border-color: transparent !important; box-shadow: none !important; }'
      ].join('\n');
    } else {
      borderTag.textContent = '';
    }
    customTag.textContent = (style.custom_css && typeof style.custom_css === 'string') ? style.custom_css : '';
  }

  function cacheBust(url) {
    return url + (url.indexOf('?') >= 0 ? '&' : '?') + '_ts=' + Date.now();
  }

  function connect(userOptions) {
    const opts = userOptions || {};
    const params = new URLSearchParams(window.location.search);
    const pluginUUID = String(opts.pluginUUID || parsePluginUUID(window.location.pathname) || '').trim();
    const widgetId = String(opts.widgetId || params.get('widget') || '').trim();
    const pathPluginToken = parsePathPluginToken(window.location.pathname);
    const queryPluginToken = String(params.get('plugin_token') || '').trim();
    const optPluginToken = String(opts.pluginToken || '').trim();
    const authParamName = 'plugin_token';
    const pluginToken = pathPluginToken || queryPluginToken || optPluginToken;
    const embedded = params.get('embedded') === '1';
    const preview = params.get('preview') === '1';
    let expectedParentOrigin = window.location.origin;
    try {
      expectedParentOrigin = new URL(window.location.href).origin;
    } catch (_) {}

    if (document.documentElement) {
      document.documentElement.classList.toggle('tc-embedded', embedded);
      document.documentElement.classList.toggle('tc-preview', preview);
    }

    const q = new URLSearchParams();
    if (widgetId) q.set('widget', widgetId);
    if (pluginToken) q.set(authParamName, pluginToken);
    const qStr = q.toString();
    const qSuffix = qStr ? ('?' + qStr) : '';

    const styleListeners = [];
    const eventListeners = [];
    const reloadListeners = [];
    if (typeof opts.onStyle === 'function') styleListeners.push(opts.onStyle);
    if (typeof opts.onEvent === 'function') eventListeners.push(opts.onEvent);
    if (typeof opts.onReload === 'function') reloadListeners.push(opts.onReload);

    let lastStyle = { values: {}, custom_css: '', use_host_theme: false, hide_card_borders: false };
    let lastHostTheme = {};
    let reloadEpoch = 0;
    let liveEventSeq = 0;
    let liveStyleSeq = 0;
    const liveEventRevisions = Object.create(null);

    function attachMediaToken(valuesObj) {
      if (!pluginToken || !pluginUUID || !valuesObj || typeof valuesObj !== 'object') {
        return valuesObj || {};
      }
      const prefix = '/plugins/' + encodeURIComponent(pluginUUID) + '/media/';
      const out = {};
      Object.keys(valuesObj).forEach(function(k) {
        const v = valuesObj[k];
        if (typeof v === 'string' && v.indexOf(prefix) === 0 && v.indexOf('plugin_token=') < 0 && v.indexOf('token=') < 0) {
          out[k] = v + (v.indexOf('?') >= 0 ? '&' : '?') + authParamName + '=' + encodeURIComponent(pluginToken);
        } else {
          out[k] = v;
        }
      });
      return out;
    }

    function emitStyle(styleObj, hostTheme) {
      if (styleObj && typeof styleObj === 'object') {
        lastStyle = {
          values: attachMediaToken(Object.assign({}, styleObj.values || {})),
          custom_css: String(styleObj.custom_css || ''),
          use_host_theme: !!styleObj.use_host_theme,
          hide_card_borders: !!styleObj.hide_card_borders
        };
      }
      if (hostTheme && typeof hostTheme === 'object') {
        lastHostTheme = Object.assign({}, hostTheme);
      }
      applyStyleAndTheme(lastStyle, lastHostTheme);
      styleListeners.forEach(function(fn) {
        try {
          fn(lastStyle, lastHostTheme);
        } catch (_) {}
      });
    }

    function dispatchPluginEvent(eventName, outerOrPayload) {
      let payload = outerOrPayload;
      if (outerOrPayload && typeof outerOrPayload === 'object' && Object.prototype.hasOwnProperty.call(outerOrPayload, 'payload')) {
        payload = outerOrPayload.payload;
      }
      eventListeners.forEach(function(fn) {
        try {
          fn(eventName, payload, outerOrPayload);
        } catch (_) {}
      });
    }

    function recordLiveEvent(eventName, outerOrPayload) {
      liveEventSeq += 1;
      liveEventRevisions[eventName] = liveEventSeq;
      dispatchPluginEvent(eventName, outerOrPayload);
    }

    function fetchWidgetStyle() {
      if (!pluginUUID) return;
      const reqEpoch = reloadEpoch;
      const startStyleSeq = liveStyleSeq;
      fetch(cacheBust('/plugins/' + encodeURIComponent(pluginUUID) + '/widget-style' + qSuffix), { cache: 'no-store' })
        .then(function(r) { return r.ok ? r.json() : null; })
        .then(function(data) {
          if (!data || reqEpoch !== reloadEpoch || liveStyleSeq > startStyleSeq) return;
          emitStyle(data.style || {}, data.host_theme || {});
        })
        .catch(function() {});
    }

    function fetchState() {
      if (!pluginUUID) return;
      const reqEpoch = reloadEpoch;
      const startEventSeq = liveEventSeq;
      const startStyleSeq = liveStyleSeq;
      fetch(cacheBust('/plugins/' + encodeURIComponent(pluginUUID) + '/state' + qSuffix), { cache: 'no-store' })
        .then(function(r) { return r.ok ? r.json() : null; })
        .then(function(data) {
          if (!data || reqEpoch !== reloadEpoch) return;
          if (liveStyleSeq === startStyleSeq) {
            if (widgetId && data.styles && data.styles[widgetId]) {
              emitStyle(data.styles[widgetId], data.host_theme || lastHostTheme);
            } else if (data.host_theme) {
              emitStyle(null, data.host_theme);
            }
          }
          if (data.events && typeof data.events === 'object') {
            Object.keys(data.events).forEach(function(evName) {
              if ((liveEventRevisions[evName] || 0) <= startEventSeq) {
                dispatchPluginEvent(evName, data.events[evName]);
              }
            });
          }
        })
        .catch(function() {});
    }

    if (pluginUUID) {
      fetchWidgetStyle();

      if (!preview || opts.connectInPreview) {
        fetchState();
      }
    }

    let es = null;
    let sseReconnectTimer = null;
    let closedByCaller = false;
    let hasDisconnected = false;
    const desiredEvents = new Set(Array.isArray(opts.events) ? opts.events.filter(Boolean) : []);

    function bindEventName(name) {
      if (!name) return;
      desiredEvents.add(name);
      if (!es) return;
      es.addEventListener(name, function(ev) {
        try {
          const parsed = JSON.parse(ev.data);
          recordLiveEvent(name, parsed);
        } catch (_) {}
      });
    }

    function connectSSE() {
      if (closedByCaller || !pluginUUID || (preview && !opts.connectInPreview)) return;
      if (sseReconnectTimer) {
        clearTimeout(sseReconnectTimer);
        sseReconnectTimer = null;
      }
      if (es) {
        try { es.close(); } catch (_) {}
        es = null;
      }
      es = new EventSource('/plugins/' + encodeURIComponent(pluginUUID) + '/events' + qSuffix);
      es.onopen = function() {
        if (hasDisconnected) {
          hasDisconnected = false;
          fetchWidgetStyle();
        }
      };
      es.addEventListener('style', function(ev) {
        try {
          const parsed = JSON.parse(ev.data);
          liveStyleSeq += 1;
          emitStyle(parsed.style || {}, parsed.host_theme || lastHostTheme);
        } catch (_) {}
      });
      es.addEventListener('reload', function() {
        fetchWidgetStyle();
        if (opts.reloadOnHostReload === true) {
          window.location.reload();
        }
      });
      es.addEventListener('plugin_reloaded', function(ev) {
        let parsed = {};
        try {
          parsed = JSON.parse(ev.data || '{}');
        } catch (_) {}
        reloadEpoch += 1;
        reloadListeners.forEach(function(fn) {
          try {
            fn(parsed);
          } catch (_) {}
        });
        fetchWidgetStyle();
        fetchState();
        if (opts.reloadOnPluginReload === true) {
          window.location.reload();
        }
      });
      es.onmessage = function(ev) {
        try {
          const parsed = JSON.parse(ev.data);
          recordLiveEvent((parsed && parsed.event_name) || '', parsed);
        } catch (_) {}
      };
      es.onerror = function() {
        hasDisconnected = true;
        if (es) {
          try { es.close(); } catch (_) {}
          es = null;
        }
        if (!closedByCaller && !sseReconnectTimer) {
          sseReconnectTimer = setTimeout(connectSSE, 2000);
        }
      };
      desiredEvents.forEach(function(name) {
        es.addEventListener(name, function(ev) {
          try {
            const parsed = JSON.parse(ev.data);
            recordLiveEvent(name, parsed);
          } catch (_) {}
        });
      });
    }

    function closeConnection() {
      closedByCaller = true;
      if (sseReconnectTimer) {
        clearTimeout(sseReconnectTimer);
        sseReconnectTimer = null;
      }
      if (es) {
        try { es.close(); } catch (_) {}
        es = null;
      }
    }

    if (pluginUUID && (!preview || opts.connectInPreview)) {
      connectSSE();
    }

    window.addEventListener('beforeunload', closeConnection);
    window.addEventListener('pagehide', closeConnection);
    window.addEventListener('message', function(ev) {
      if (ev.source !== window.parent || ev.origin !== expectedParentOrigin || !ev.data) {
        return;
      }
      if (ev.data.type === 'tc:overlay:close') {
        closeConnection();
        return;
      }
      if (ev.data.type !== 'tc:overlay:style') {
        return;
      }
      if (widgetId && ev.data.widget_id && ev.data.widget_id !== widgetId) {
        return;
      }
      liveStyleSeq += 1;
      emitStyle(ev.data.style || {}, ev.data.host_theme || lastHostTheme);
    });

    return {
      pluginUUID: pluginUUID,
      widgetId: widgetId,
      embedded: embedded,
      preview: preview,
      onStyle: function(fn) {
        if (typeof fn === 'function') {
          styleListeners.push(fn);
          fn(lastStyle, lastHostTheme);
        }
      },
      onEvent: function(fnOrName, maybeFn) {
        if (typeof fnOrName === 'string' && typeof maybeFn === 'function') {
          bindEventName(fnOrName);
          eventListeners.push(function(evName, payload, outer) {
            if (evName === fnOrName) maybeFn(payload, outer);
          });
        } else if (typeof fnOrName === 'function') {
          eventListeners.push(fnOrName);
        }
      },
      subscribeEvent: function(name) {
        bindEventName(name);
      },
      onReload: function(fn) {
        if (typeof fn === 'function') {
          reloadListeners.push(fn);
        }
      },
      close: closeConnection
    };
  }

  global.TownCrierOverlay = {
    connect: connect,
    parsePluginUUID: parsePluginUUID
  };
})(window);
