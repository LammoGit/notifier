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

function storyEntries(body) {
  var seen = {};
  var entries = [];
  var item = /<li\b[^>]*class\s*=\s*["'][^"']*\bstory\b[^"']*["'][^>]*>([\s\S]*?)<\/li>/gi;
  var match;
  while ((match = item.exec(String(body))) !== null) {
    var block = match[1];
    var link = block.match(/href\s*=\s*["'](\/stories\/\d+-[^"'#?]+)["']/i);
    var title = block.match(/<a\b[^>]*class\s*=\s*["'][^"']*\bname\b[^"']*["'][^>]*>([\s\S]*?)<\/a>/i);
    if (!link || !title) continue;
    var text = visibleText(title[1]);
    if (!text) continue;
    var entry = link[1] + "\t" + text;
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
  return storyEntries(previousBody) !== storyEntries(currentBody);
}
