package lan

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// Reference hashes come from the independent "qrcode" npm encoder (byte mode,
// level L, forced mask): SHA-256 of the matrix as row-major '0'/'1' text.
var qrReference = []struct {
	text    string
	mask    int
	version int
	hash    string
}{
	{"hi", 0, 1, "4884894b9f1a6f9f6a8135a216d0c165f87cf0c5937776ad3ccfa89226fca60b"},
	{"hi", 1, 1, "fba8f61af988ac71816476b89e0e1433db79433d2355e667dd998c451547d409"},
	{"hi", 2, 1, "e478d47c2569cb1fe6ace77c092116dfaa5b4d7872ab66817554209096c0acd3"},
	{"hi", 3, 1, "6b3e027f2dfe498c13167fd3b17dae4107dd159eedb62bcb039baed7c2c242dd"},
	{"hi", 4, 1, "7ae789aaa57ab22b5ea321d4fb6521e50f548c1bb452304c252d1d6c9e342e47"},
	{"hi", 5, 1, "be64c1d34039aec4f0a2e42695639df2432321e8630f3b0980ef73478bfa6e58"},
	{"hi", 6, 1, "26a8e3a12d26bd8a9aeeeeddc2977eda4361e3dbd53d440b27826e6dd549088f"},
	{"hi", 7, 1, "fca30babd567c52dc8f2bf6b33cc6dda14f8a165393e60670998104511ae7dc0"},
	{"http://192.168.1.23:8080/", 0, 2, "e83974914cd1a36862c159d21bdcbe77d6890696ff9767365abbc23d14e58465"},
	{"http://192.168.1.23:8080/", 1, 2, "061e33ccbce8db9f89c38e512942c01d6a83394724fae919d34fdcd7063e9d33"},
	{"http://192.168.1.23:8080/", 2, 2, "a8c80b748ed79f3a9bd86b01a9760d204e93d916c6e54482ade4bc0b48a919c8"},
	{"http://192.168.1.23:8080/", 3, 2, "950556384be37f0dd74139a151d4c5b4a2efbc0cd80cf0d8d28f87e80d68e45e"},
	{"http://192.168.1.23:8080/", 4, 2, "624130554fcaf9745ccce8da9aa52e9eacba8583aeffee2c156b544878031223"},
	{"http://192.168.1.23:8080/", 5, 2, "0c347bb5863f14cc9d29aa25fdf680f5299bf07d02f5e8df52d839dc70f6d0cd"},
	{"http://192.168.1.23:8080/", 6, 2, "670bdd4477dcaa2163ae29f52deb5b9c8ef9b4d6c3fb8b176a77bf9065471197"},
	{"http://192.168.1.23:8080/", 7, 2, "1a64282efc9eb38442563550c576e24ef1c0cc8c3d7c1b897c7aeffeb0b06818"},
	{"https://clyp.local:8443/receive/#code=123456", 0, 3, "5c90055a1c2da93e38644db1caf870b0159984dd4db9d691ccb0de83179ace16"},
	{"https://clyp.local:8443/receive/#code=123456", 1, 3, "8bd1bac59f2c24744e4698b47eb49e2ceba4ff4d7aac8261f7e7dc984be30685"},
	{"https://clyp.local:8443/receive/#code=123456", 2, 3, "eab2cd80711617a816b85e9e828d9edc318d7c68ebd4d4bb687306307bfa7aeb"},
	{"https://clyp.local:8443/receive/#code=123456", 3, 3, "95a62f3708bffd2e224e7229329d9aa88db9460bf3a8b67a072a167b454b65eb"},
	{"https://clyp.local:8443/receive/#code=123456", 4, 3, "40aea4281919007be5f82c7eca0d3b19354e444d277ad2b5445ef7aad534eb94"},
	{"https://clyp.local:8443/receive/#code=123456", 5, 3, "ef40a696fd5e8eac159e68c305c3d56509b0b5626277923b30b07f2340d89668"},
	{"https://clyp.local:8443/receive/#code=123456", 6, 3, "e9646b5f01c7b58850a4376b73fc13367ae6557a6151ff003cd65c9c3c82bfeb"},
	{"https://clyp.local:8443/receive/#code=123456", 7, 3, "9fec3dfd62e7fb2be077b2cc96a596d2217e29f6d7cf2641f2c6572ada4beeb5"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 0, 5, "d393de09febba368e966798e59ef7331fcd6d8dd7087293409bcb4bd27e5790f"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 1, 5, "31e5c431eb27241b82dd37b85f4841a118cb7e5a4c5b8ef5b1da635f7c7b9830"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 2, 5, "4b48f704828c50a3e907e3aec30a486fb91eaea43d311fa142c4d18e17e53228"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 3, 5, "7fe31afe3733e3fe4d2fa13cc30c086e78b609872e1b24ad2e35d9e37850aabf"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 4, 5, "0923ded02d0d4aaa9bdf7f3a40e94fe528e5e21b94bd0fcc1a1e578c1a5a0210"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 5, 5, "77ae5d5f1fedd90d655cc11aa82969be10201cc08368179b74e4a5861ff1e2be"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 6, 5, "7e2f27d634ab9e36c773ea0596654b007ddf60933b556c6136c18533bb94ed58"},
	{"http://[fe80::1]:8080/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", 7, 5, "0d0ea3a241e14dff409940b2876cb355a0bf7fbd545396d90c1a5f847b1c1535"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 0, 6, "ee947568d6779e9f2e61cdc8fc83a0c77739b16ce3fbb4fa706f158f72d49f0e"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 1, 6, "1d7b446678d2912e09b35823c982d3d47ed662e3d3d054094a16d88ae0101c24"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 2, 6, "8c67a2d5a0a3d007bf8b7846e32486022ccebcd1ffb27ff40b40c0ce941ec161"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 3, 6, "d4ce9106430e971542193fe1ecbfd5108875056df570abba7b4657758a0051cf"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 4, 6, "ef4076b72e649d64b7f9ff2362253524da13615289f74f204a2bb41c344740af"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 5, 6, "fca653df1680ee0a5a841680ed6c51c203dfa00dc340334ad1458d85061ab261"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 6, 6, "368fc8607fb73a07f18f74c4b3b8a41efab4308c0da6e6ec0c9ee553fba81c64"},
	{"https://10.0.0.5:8443/abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij", 7, 6, "d4e5999a4d5e95f13d7332db2c503e43bf003217e8abe300e049804d453b4e06"},
}

func matrixHash(q QR) string {
	var b strings.Builder
	for y := 0; y < q.Size; y++ {
		for x := 0; x < q.Size; x++ {
			if q.Modules[y][x] {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func TestEncodeQRMatchesReferenceEncoder(t *testing.T) {
	for _, ref := range qrReference {
		q, err := encodeQR(ref.text, ref.mask)
		if err != nil {
			t.Fatalf("encode %q: %v", ref.text, err)
		}
		if q.Version != ref.version {
			t.Errorf("%q: version = %d, want %d", ref.text, q.Version, ref.version)
		}
		if got := matrixHash(q); got != ref.hash {
			t.Errorf("%q mask %d: matrix differs from reference", ref.text, ref.mask)
		}
	}
}

func TestEncodeQRPicksAMaskAndRejectsLongText(t *testing.T) {
	q, err := EncodeQR("http://192.168.1.23:8080/")
	if err != nil {
		t.Fatal(err)
	}
	if q.Mask < 0 || q.Mask > 7 || q.Size != 17+4*q.Version {
		t.Fatalf("unexpected symbol: version %d size %d mask %d", q.Version, q.Size, q.Mask)
	}
	if !strings.Contains(q.Terminal(), "█") {
		t.Fatal("terminal rendering has no dark modules")
	}
	if _, err := EncodeQR(strings.Repeat("a", 135)); err != ErrQRTooLong {
		t.Fatalf("err = %v, want ErrQRTooLong", err)
	}
	if _, err := EncodeQR(strings.Repeat("a", 134)); err != nil {
		t.Fatalf("134 bytes must fit version 6: %v", err)
	}
}
