import hashlib
import hmac


def verify(secret, body, header):
    """secret: webhook_secret; body: corpo cru (bytes); header: valor de X-MeuZap-Signature."""
    if not header or not header.startswith("sha256="):
        return False
    expected = "sha256=" + hmac.new(secret.encode(), body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, header)
