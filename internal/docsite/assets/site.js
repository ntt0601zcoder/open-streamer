// The search page of the Open Streamer documentation (R-DC10).
//
// The page holds an empty result list that names the index (data-index) and the site's root
// (data-root). This script loads the index once, then scores the pages on every change of the
// query. It builds the results with createElement and textContent only, so no text of a page is
// ever read as markup.
(function () {
  "use strict";

  var results = document.querySelector("ol.results[data-index]");
  if (!results) {
    return;
  }
  var main = results.parentNode;
  var form = main.querySelector("form.search");
  var input = form.querySelector("input[name=q]");
  var status = main.querySelector(".status");
  var root = results.getAttribute("data-root");
  var pages = null;
  var failed = false;
  var limit = 50;

  // tokens lower-cases text and splits it on every character that is not a letter or a digit.
  // A token of one character is dropped.
  function tokens(text) {
    return String(text).toLowerCase().split(/[^\p{L}\p{N}]+/u).filter(function (token) {
      return Array.from(token).length > 1;
    });
  }

  // count is the number of tokens that term is a prefix of.
  function count(list, term) {
    var n = 0;
    for (var i = 0; i < list.length; i++) {
      if (list[i].startsWith(term)) {
        n++;
      }
    }
    return n;
  }

  // score is 0 unless every term matches the page. A match counts 10 in the title, 5 in a heading
  // and 1 in the text.
  function score(page, terms) {
    var total = 0;
    for (var i = 0; i < terms.length; i++) {
      var s = 10 * count(page.title, terms[i]) + 5 * count(page.headings, terms[i]) + count(page.text, terms[i]);
      if (s === 0) {
        return 0;
      }
      total += s;
    }
    return total;
  }

  // find is where term first starts a word of lower, or -1.
  function find(lower, term) {
    var at = lower.indexOf(term);
    while (at > 0 && /[\p{L}\p{N}]/u.test(lower.charAt(at - 1))) {
      at = lower.indexOf(term, at + 1);
    }
    return at;
  }

  // excerpt is the text around the first place a term appears, on one line. It starts at a word.
  function excerpt(text, terms) {
    var lower = text.toLowerCase();
    var at = -1;
    for (var i = 0; i < terms.length && at < 0; i++) {
      at = find(lower, terms[i]);
    }
    var start = Math.max(0, at - 60);
    if (start > 0) {
      var space = text.indexOf(" ", start);
      start = space >= 0 && space < at ? space + 1 : at;
    }
    var part = text.slice(start, start + 200).replace(/\s+/g, " ").trim();
    return (start > 0 ? "… " : "") + part + (start + 200 < text.length ? " …" : "");
  }

  function clear() {
    while (results.firstChild) {
      results.removeChild(results.firstChild);
    }
  }

  function show(query) {
    clear();
    if (failed) {
      status.textContent = "The search index could not be loaded.";
      return;
    }
    if (pages === null) {
      status.textContent = "Loading the search index.";
      return;
    }
    var terms = tokens(query);
    if (terms.length === 0) {
      status.textContent = query.trim() === "" ? "" : "Type a word of two characters or more.";
      return;
    }
    var found = [];
    for (var i = 0; i < pages.length; i++) {
      var s = score(pages[i], terms);
      if (s > 0) {
        found.push({ page: pages[i], score: s });
      }
    }
    found.sort(function (a, b) {
      return b.score - a.score || a.page.entry.title.localeCompare(b.page.entry.title) ||
        a.page.entry.url.localeCompare(b.page.entry.url);
    });
    if (found.length === 0) {
      status.textContent = "No page matches.";
      return;
    }
    status.textContent = found.length === 1 ? "1 page matches." : found.length + " pages match." +
      (found.length > limit ? " The first " + limit + " are shown." : "");
    found.slice(0, limit).forEach(function (hit) {
      var entry = hit.page.entry;
      var item = document.createElement("li");
      var link = document.createElement("a");
      link.setAttribute("href", root + entry.url);
      link.textContent = entry.title;
      item.appendChild(link);
      if (entry.section) {
        var section = document.createElement("span");
        section.className = "section";
        section.textContent = entry.section;
        item.appendChild(section);
      }
      var text = document.createElement("p");
      text.textContent = excerpt(entry.text, terms);
      item.appendChild(text);
      results.appendChild(item);
    });
  }

  function remember(query) {
    var address = window.location.pathname + (query === "" ? "" : "?q=" + encodeURIComponent(query));
    window.history.replaceState(null, "", address);
  }

  var first = new URLSearchParams(window.location.search).get("q") || "";
  var boxes = document.querySelectorAll("input[name=q]");
  for (var i = 0; i < boxes.length; i++) {
    boxes[i].value = first;
  }
  input.addEventListener("input", function () {
    remember(input.value);
    show(input.value);
  });
  form.addEventListener("submit", function (event) {
    event.preventDefault();
    remember(input.value);
    show(input.value);
  });
  show(first);

  fetch(results.getAttribute("data-index")).then(function (response) {
    if (!response.ok) {
      throw new Error("no index");
    }
    return response.json();
  }).then(function (entries) {
    pages = entries.map(function (entry) {
      return {
        entry: entry,
        title: tokens(entry.title),
        headings: tokens(entry.headings.join(" ")),
        text: tokens(entry.text)
      };
    });
    show(input.value);
  }).catch(function () {
    failed = true;
    show(input.value);
  });
})();
