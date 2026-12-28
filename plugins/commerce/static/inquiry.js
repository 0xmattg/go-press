// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// Opens the contact form of a product in a dialog. The buttons are ordinary
// links to a page with the same form, so without this script, or when anything
// here goes wrong, the visitor gets that page instead.
//
// A signed-out visitor has to sign in first. The script then dispatches
// gopress:login:required on the button. A theme with a sign-in dialog of its
// own calls preventDefault() and returns the visitor to detail.returnTo
// afterwards; otherwise the visitor goes to the sign-in page.
(function () {
  "use strict";

  var script = document.currentScript;
  if (!window.fetch || !window.DOMParser || !window.HTMLDialogElement) {
    return;
  }

  var dialog = null;
  var shownURL = "";
  var busy = false;

  // The style sheet goes first in the head, so the theme's own rules win.
  var style = script && script.getAttribute("data-style");
  if (style) {
    var link = document.createElement("link");
    link.rel = "stylesheet";
    link.href = style;
    document.head.insertBefore(link, document.head.firstChild);
  }

  function request(url, options) {
    options.credentials = "same-origin";
    options.headers = { "X-Commerce-Dialog": "1" };
    return fetch(url, options).then(function (response) {
      if (response.status === 401) {
        return { signedOut: true };
      }
      return response.text().then(function (text) {
        var page = new DOMParser().parseFromString(text, "text/html");
        return { panel: page.querySelector("[data-commerce-inquiry-panel]") };
      });
    });
  }

  function signIn(origin, url) {
    var event = new CustomEvent("gopress:login:required", { bubbles: true, cancelable: true, detail: { returnTo: url } });
    if (origin.dispatchEvent(event)) {
      window.location.href = url;
    }
  }

  function show(panel) {
    if (!dialog) {
      dialog = document.createElement("dialog");
      dialog.className = "commerce-inquiry-dialog";
      dialog.setAttribute("aria-labelledby", "commerce-inquiry-title");
      dialog.addEventListener("click", function (event) {
        if (event.target.closest("[data-commerce-inquiry-close]")) {
          event.preventDefault();
          dialog.close();
        }
      });
      dialog.addEventListener("submit", submit);
      document.body.appendChild(dialog);
    }
    dialog.replaceChildren(document.importNode(panel, true));
    dialog.querySelector(".commerce-inquiry-close").hidden = false;
    if (!dialog.open) {
      dialog.showModal();
    }
    dialog.scrollTop = 0;
    (dialog.querySelector("[data-commerce-inquiry-focus]") || dialog.querySelector("#commerce-inquiry-title")).focus();
  }

  function submit(event) {
    var form = event.target;
    var button = form.querySelector("[type=submit]");
    event.preventDefault();
    if (busy) {
      return;
    }
    busy = true;
    button.setAttribute("aria-busy", "true");
    request(form.action, { method: "POST", body: new URLSearchParams(new FormData(form)) }).then(function (result) {
      if (result.signedOut) {
        dialog.close();
        signIn(document.body, shownURL);
      } else if (result.panel) {
        show(result.panel);
      } else {
        throw new Error("no form in the answer");
      }
    }).catch(function () {
      // Keep what the visitor typed.
      var problem = form.querySelector("[role=alert]") || form.insertBefore(document.createElement("div"), form.firstChild);
      problem.className = "commerce-alert";
      problem.setAttribute("role", "alert");
      problem.textContent = form.getAttribute("data-failed");
    }).then(function () {
      busy = false;
      button.removeAttribute("aria-busy");
    });
  }

  document.addEventListener("click", function (event) {
    var opener = event.target.closest("a[data-commerce-inquiry]");
    if (!opener || event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
      return;
    }
    event.preventDefault();
    var url = opener.getAttribute("href");
    // A form closed by accident comes back with what was typed.
    if (dialog && shownURL === url && dialog.querySelector("[data-commerce-inquiry-form]")) {
      dialog.showModal();
      return;
    }
    if (busy) {
      return;
    }
    busy = true;
    opener.setAttribute("aria-busy", "true");
    request(url, {}).then(function (result) {
      if (result.signedOut) {
        signIn(opener, url);
      } else if (result.panel) {
        shownURL = url;
        show(result.panel);
      } else {
        window.location.href = url;
      }
    }).catch(function () {
      window.location.href = url;
    }).then(function () {
      busy = false;
      opener.removeAttribute("aria-busy");
    });
  });
})();
