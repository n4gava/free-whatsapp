const crypto = require("crypto");

// secret: webhook_secret; body: corpo cru (Buffer); header: valor de X-MeuZap-Signature.
module.exports = function verify(secret, body, header) {
  if (typeof header !== "string" || !header.startsWith("sha256=")) return false;
  const expected = Buffer.from("sha256=" + crypto.createHmac("sha256", secret).update(body).digest("hex"));
  const got = Buffer.from(header);
  return got.length === expected.length && crypto.timingSafeEqual(got, expected);
};
