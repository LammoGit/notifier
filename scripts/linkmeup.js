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
  var anchor = /<a\b([^>]*)>([\s\S]*?)<\/a>/gi;
  var match;
  while ((match = anchor.exec(String(body))) !== null) {
    if (!/\bclass\s*=\s*["'][^"']*\bcontent_home_blocks_body_article_bottom_title\b/.test(match[1])) continue;
    var title = visibleText(match[2]);
    if (!title || seen[title]) continue;
    seen[title] = true;
    titles.push(title);
  }
  return titles;
}

function shouldNotify(input) {
  if (!input.previousBody) return false;
  var oldTitles = articleTitles(input.previousBody);
  var newTitles = articleTitles(input.currentBody);
  var oldSet = {};
  var i;
  for (i = 0; i < oldTitles.length; i++) oldSet[oldTitles[i]] = true;
  var added = [];
  for (i = 0; i < newTitles.length; i++) {
    if (!oldSet[newTitles[i]]) added.push(newTitles[i]);
  }
  if (added.length === 0) return false;
  var message = added.length === 1
    ? "New post on " + input.url + " - " + added[0] + "!"
    : "New posts on " + input.url + "!\n" + added.join("\n");
  return message;
}
