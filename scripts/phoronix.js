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

function articleEntries(body) {
  var seen = {};
  var entries = [];
  var anchor = /<a\b[^>]*href\s*=\s*["'](\/(?:news|review)\/[^"'?#]+)[^"']*["'][^>]*>([\s\S]*?)<\/a>/gi;
  var match;
  while ((match = anchor.exec(String(body))) !== null) {
    var path = match[1];
    if (path.split("/").length !== 3) continue;
    var title = visibleText(match[2]);
    if (!title) continue;
    var entry = path + "\t" + title;
    if (!seen[entry]) {
      seen[entry] = true;
      entries.push(entry);
    }
  }
  entries.sort();
  return entries.join("\n");
}

function shouldNotify(input) {
  var previousBody = input.previousBody;
  var currentBody = input.currentBody;
  if (!previousBody) return false;
  return articleEntries(previousBody) !== articleEntries(currentBody);
}
