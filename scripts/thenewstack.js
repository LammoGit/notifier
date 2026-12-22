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

function articleTitles(body) {
  var seen = {};
  var titles = [];
  var heading = /<div\b[^>]*class\s*=\s*["'][^"']*\bpost-title\b[^"']*["'][^>]*>([\s\S]*?)<\/div>/gi;
  var match;
  while ((match = heading.exec(String(body))) !== null) {
    var title = visibleText(match[1]);
    if (!title || seen[title]) continue;
    seen[title] = true;
    titles.push(title);
  }
  titles.sort();
  return titles;
}

function shouldNotify(input) {
  if (!input.previousBody) return false;
  var oldTitles = articleTitles(input.previousBody);
  var newTitles = articleTitles(input.currentBody);
  return oldTitles.join("\n") !== newTitles.join("\n");
}
