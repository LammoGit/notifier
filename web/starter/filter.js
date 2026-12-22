// Example filter: compare the sorted list of elements with a given CSS class.
// Change TARGET_CLASS to the class of the items you want to watch.
//
// This runs only after the page hash has changed.
// input: { url, title, alg, previousHash, hash, previousBody, currentBody }
// Return true for the regular message, false to ignore the change,
// a string for a custom message, or an array of strings for several messages.
var TARGET_CLASS = "title";

function decodeEntities(text) {
  return String(text)
    .replace(/&nbsp;/gi, " ")
    .replace(/&amp;/gi, "&")
    .replace(/&quot;/gi, '"')
    .replace(/&#39;|&#x27;/gi, "'")
    .replace(/&lt;/gi, "<")
    .replace(/&gt;/gi, ">")
    .replace(/&#(\d+);/g, function (_, n) { return String.fromCharCode(parseInt(n, 10)); });
}

function visibleText(html) {
  return decodeEntities(String(html).replace(/<[^>]*>/g, " "))
    .replace(/\s+/g, " ")
    .trim();
}

function classItems(body, className) {
  var name = className.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  var pattern = new RegExp(
    '<([a-z0-9]+)\\b[^>]*class\\s*=\\s*["\'][^"\']*\\b' + name + '\\b[^"\']*["\'][^>]*>([\\s\\S]*?)<\\/\\1>',
    "gi"
  );
  var seen = {};
  var items = [];
  var match;
  while ((match = pattern.exec(String(body))) !== null) {
    var text = visibleText(match[2]);
    if (!text || seen[text]) continue;
    seen[text] = true;
    items.push(text);
  }
  items.sort();
  return items;
}

function shouldNotify(input) {
  if (!input.previousBody) return false;
  var previousItems = classItems(input.previousBody, TARGET_CLASS);
  var currentItems = classItems(input.currentBody, TARGET_CLASS);
  return previousItems.join("\n") !== currentItems.join("\n");
}
