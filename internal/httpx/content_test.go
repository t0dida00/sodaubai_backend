package httpx

import "testing"

func TestHasCode(t *testing.T) {
	for _, text := range []string{
		"<script>alert(1)</script>",
		"xin chào <img src=x onerror=alert(1)>",
		"<svg/onload=alert(1)>",
		"</textarea><b>",
		"< script >",
		"<!-- hidden -->",
		"<?php system('ls'); ?>",
		"javascript:alert(1)",
		"JaVaScRiPt :alert(1)",
		"vbscript:msgbox",
		"data:text/html;base64,PHNjcmlwdD4=",
		`" onmouseover="alert(1)`,
		"width: expression(alert(1))",
		"tên‮ban‬", // bidirectional override
		"null\x00byte",
		"bell\x07",
	} {
		if !HasCode(text) {
			t.Errorf("HasCode(%q) = false, want true", text)
		}
	}
	for _, text := range []string{
		"Quán phở ở Quận 3 tính tiền gấp đôi, chủ quán còn mắng khách.",
		"Giá 3 < 5 triệu và lợi nhuận > 20%", // comparison signs, not tags
		"Email: an@example.com, SĐT 0901 234 567",
		"https://www.facebook.com/groups/a/posts/1?ref=share&id=2",
		"Dòng một\nDòng hai\tcó tab",
		"Họ là ông Online = người bán hàng", // a word that only looks like a handler
		"Chuyện xảy ra lúc 9h <3",
		"",
	} {
		if HasCode(text) {
			t.Errorf("HasCode(%q) = true, want false", text)
		}
	}
}
