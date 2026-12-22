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

function postEntries(body) {
  var seen = {};
  var entries = [];
  var anchor = /<a\b[^>]*href\s*=\s*["']([^"']+)["'][^>]*>([\s\S]*?)<\/a>/gi;
  var match;
  while ((match = anchor.exec(String(body))) !== null) {
    var href = match[1];
    var pathMatch = href.match(/^(?:https?:\/\/[^\/]+)?(\/blog\/[^?#]+)/i);
    if (!pathMatch) continue;
    var path = pathMatch[1].replace(/\/+$/, "");
    var parts = path.split("/");
    if (parts.length !== 4 || parts[1].toLowerCase() !== "blog" || parts[2].toLowerCase() === "page") continue;
    var title = visibleText(match[2]);
    if (!title) continue;
    var entry = "https://slack.com" + path + "\t" + title;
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
  return postEntries(previousBody) !== postEntries(currentBody);
}
