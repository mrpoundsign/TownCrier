(() => {
  const subnav = document.querySelector('.sidebar-subnav');
  if (!subnav) return;

  const navLinks = Array.from(subnav.querySelectorAll('a[href^="#"]'));
  if (navLinks.length === 0) return;

  if (typeof CSS !== 'undefined' && CSS.supports && CSS.supports('scroll-target-group: auto')) {
    const syncAriaCurrent = () => {
      const currentLink = subnav.querySelector('a:target-current');
      navLinks.forEach((link) => {
        if (link === currentLink) {
          link.setAttribute('aria-current', 'true');
        } else {
          link.removeAttribute('aria-current');
        }
      });
    };
    syncAriaCurrent();
    document.addEventListener('scrollend', syncAriaCurrent, { passive: true });
    return;
  }

  const sections = navLinks
    .map((link) => {
      const id = link.getAttribute('href').slice(1);
      return document.getElementById(id);
    })
    .filter(Boolean);

  if (sections.length === 0 || typeof IntersectionObserver === 'undefined') return;

  const setActiveId = (activeId) => {
    navLinks.forEach((link) => {
      const isActive = link.getAttribute('href') === `#${activeId}`;
      link.classList.toggle('target-current', isActive);
      if (isActive) {
        link.setAttribute('aria-current', 'true');
      } else {
        link.removeAttribute('aria-current');
      }
    });
  };

  const observer = new IntersectionObserver(
    (entries) => {
      entries.forEach((entry) => {
        if (entry.isIntersecting) {
          setActiveId(entry.target.id);
        }
      });
    },
    { rootMargin: '-20% 0px -65% 0px', threshold: 0 }
  );

  sections.forEach((section) => observer.observe(section));
})();

(() => {
  const timers = new WeakMap();
  let lastMessage = '';

  function report(button, ok) {
    const tip = button.nextElementSibling;
    if (!tip) return;
    clearTimeout(timers.get(button));
    button.removeAttribute('data-copied');
    button.removeAttribute('data-failed');
    let message = ok ? 'Copied' : 'Copy failed';
    if (message === lastMessage) {
      message += '\u00A0';
    }
    lastMessage = message;
    tip.textContent = '';
    void button.offsetWidth;
    button.setAttribute(ok ? 'data-copied' : 'data-failed', '');
    requestAnimationFrame(() => {
      tip.textContent = message;
    });
    timers.set(
      button,
      setTimeout(() => {
        button.removeAttribute('data-copied');
        button.removeAttribute('data-failed');
        tip.textContent = '';
      }, 2000)
    );
  }

  async function copy(button, target) {
    if (!target) return;
    const text = target.matches('input, textarea')
      ? target.value
      : target.innerText.trim();
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      report(button, true);
    } catch {
      report(button, false);
    }
  }

  if ('CommandEvent' in window) {
    document.addEventListener(
      'command',
      (event) => {
        if (event.command && event.command.startsWith('--copy')) {
          copy(event.source, event.target);
        }
      },
      true
    );
  } else {
    document.addEventListener('click', (event) => {
      const button = event.target.closest('button[command^="--copy"]');
      if (!button) return;
      const targetId = button.getAttribute('commandfor');
      const target = targetId ? document.getElementById(targetId) : null;
      if (target) {
        copy(button, target);
      }
    });
  }
})();

// Screenshot Lightbox (<dialog> with accessible light-dismiss and top-layer transitions)
(function () {
  var images = document.querySelectorAll(".media-card img");
  if (!images.length) {
    return;
  }

  var dialog = document.createElement("dialog");
  dialog.className = "lightbox-dialog";
  dialog.setAttribute("closedby", "any");
  dialog.setAttribute("aria-labelledby", "lightbox-caption");

  var header = document.createElement("div");
  header.className = "lightbox-header";

  var caption = document.createElement("div");
  caption.id = "lightbox-caption";
  caption.className = "lightbox-caption";

  var closeBtn = document.createElement("button");
  closeBtn.type = "button";
  closeBtn.className = "lightbox-close";
  closeBtn.textContent = "Close (Esc)";

  header.appendChild(caption);
  header.appendChild(closeBtn);

  var body = document.createElement("div");
  body.className = "lightbox-body";

  var fullImg = document.createElement("img");
  fullImg.className = "lightbox-img";
  fullImg.alt = "";
  fullImg.setAttribute("fetchpriority", "low");
  body.appendChild(fullImg);

  dialog.appendChild(header);
  dialog.appendChild(body);
  document.body.appendChild(dialog);

  var canTransitionDisplayResult = null;
  function canTransitionDisplay() {
    if (canTransitionDisplayResult !== null) {
      return canTransitionDisplayResult;
    }
    if (!CSS.supports("transition-behavior", "allow-discrete")) {
      canTransitionDisplayResult = false;
      return false;
    }
    var el = document.createElement("div");
    el.style.cssText =
      "position:fixed;inset:0;pointer-events:none;opacity:0;" +
      "display:none;transition:display 0.1s allow-discrete";
    document.body.appendChild(el);
    el.getBoundingClientRect();
    el.style.display = "block";
    var hasAnim = el.getAnimations().length > 0;
    el.remove();
    canTransitionDisplayResult = hasAnim;
    return hasAnim;
  }

  function supportsTopLayerExit() {
    return typeof CSS !== "undefined" &&
      typeof CSS.supports === "function" &&
      CSS.supports("selector(:modal)") &&
      canTransitionDisplay();
  }

  function closeTopLayer(targetDialog) {
    if (!targetDialog.open) {
      return;
    }
    if (supportsTopLayerExit()) {
      targetDialog.close();
      return;
    }
    targetDialog.dataset.closing = "";
    var animations = targetDialog.getAnimations({ subtree: true });
    if (!animations.length) {
      delete targetDialog.dataset.closing;
      targetDialog.close();
      return;
    }
    Promise.allSettled(
      animations.map(function (a) {
        return a.finished;
      })
    ).then(function () {
      if (targetDialog.open && "closing" in targetDialog.dataset) {
        delete targetDialog.dataset.closing;
        targetDialog.close();
      }
    });
  }

  closeBtn.addEventListener("click", function () {
    closeTopLayer(dialog);
  });

  dialog.addEventListener("cancel", function (event) {
    if (!supportsTopLayerExit()) {
      event.preventDefault();
      closeTopLayer(dialog);
    }
  });

  if (!("closedBy" in HTMLDialogElement.prototype)) {
    dialog.addEventListener("click", function (event) {
      if (event.target !== dialog) {
        return;
      }
      var rect = dialog.getBoundingClientRect();
      var clickedInDialog =
        rect.top <= event.clientY &&
        event.clientY <= rect.top + rect.height &&
        rect.left <= event.clientX &&
        event.clientX <= rect.left + rect.width;
      if (!clickedInDialog) {
        closeTopLayer(dialog);
      }
    });
  }

  function openLightbox(img, figureCaptionText) {
    delete dialog.dataset.closing;
    fullImg.src = img.currentSrc || img.src;
    fullImg.alt = img.alt || "";
    caption.textContent = figureCaptionText || img.alt || "Screenshot preview";
    dialog.showModal();
  }

  images.forEach(function (img) {
    var parent = img.parentElement;
    if (!parent) {
      return;
    }
    var figcaption = parent.querySelector("figcaption");
    var captionText = figcaption ? figcaption.textContent.trim() : img.alt;

    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "media-zoom-btn";
    btn.setAttribute("aria-label", "Enlarge screenshot: " + (img.alt || "TownCrier UI"));

    parent.insertBefore(btn, img);
    btn.appendChild(img);

    if (figcaption) {
      var hint = document.createElement("span");
      hint.className = "media-zoom-hint";
      hint.textContent = "Click to enlarge";
      figcaption.appendChild(hint);
    }

    btn.addEventListener("click", function () {
      openLightbox(img, captionText);
    });
  });
})();
