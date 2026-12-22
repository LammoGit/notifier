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

function publicationTitles(body) {
  var seen = {};
  var titles = [];
  var anchor = /<a\b([^>]*)>([\s\S]*?)<\/a>/gi;
  var match;
  while ((match = anchor.exec(String(body))) !== null) {
    if (!/\bclass\s*=\s*["'][^"']*\brow-card__heading\b/.test(match[1])) continue;
    var title = visibleText(match[2]);
    if (!title || seen[title]) continue;
    seen[title] = true;
    titles.push(title);
  }
  titles.sort();
  return titles;
}

function shouldNotify(input) {
  if (!input.previousBody) return false;
  var oldTitles = publicationTitles(input.previousBody);
  var newTitles = publicationTitles(input.currentBody);
  return oldTitles.join("\n") !== newTitles.join("\n");
}
