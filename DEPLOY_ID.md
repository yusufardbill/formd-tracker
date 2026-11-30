# Panduan deploy (untuk Ucup)

Project ini Actor Apify murni Go, tanpa dependensi luar (stdlib saja). Karena tidak ada SDK Go resmi,
kontrak platform (input, dataset, state, batas biaya) dipanggil langsung lewat REST API di `apify.go`.

## Yang sudah diuji, dan yang BELUM

Sudah diuji di sandbox (`go test -race` lolos, plus smoke test binary lawan server SEC palsu):
- parsing index harian, parsing XML Form D (dari sampel sintetis), filter, incremental, batas item
- klien Apify lawan server palsu: input, push dataset, named store untuk state, hitung sisa budget
- run kedua tidak menduplikasi, partial day tidak melompati state, skema berubah = run gagal dan state aman

**Belum terverifikasi (sandbox tidak bisa menjangkau sec.gov, diblokir kebijakan jaringan):**
1. Parser belum pernah melihat Form D asli. Struktur XML saya tulis dari pengetahuan skema, bukan dari sampel SEC.
2. Format `form.YYYYMMDD.idx` dan path `daily-index/YYYY/QTRn/` dari ingatan dan dokumentasi SEC yang
   hanya menyebut folder `daily-index`.
3. Apakah event `apify-default-dataset-item` tertagih otomatis saat push lewat REST (dokumen hanya
   menyebut `pushData()` di SDK).
4. Named store untuk state mungkin ditolak di mode "limited permissions". Kalau ditolak, Actor tetap
   jalan tanpa incremental dan mencatat WARN.
5. `Dockerfile` belum di-build di sini. Key `minMemoryMbytes`/`maxMemoryMbytes` di `actor.json` juga
   belum dicek ke validator Apify.

## Langkah 1: smoke test ke SEC asli di laptop lo (10 menit)

```bash
cd formd-tracker
export SEC_USER_AGENT="Billy billya749@gmail.com"   # wajib email asli, ini identitas ke SEC
mkdir -p storage/key_value_stores/default
echo '{"maxItems":20,"sinceDate":"2026-11-25","incremental":false}' > storage/key_value_stores/default/INPUT.json
go run .
```

Hasil ada di `storage/datasets/default/*.json`. Cek:
- `companyName`, `state`, `industryGroup` terisi, dan `totalOfferingAmountUsd` ada angkanya.
- Log tidak penuh `WARN ... entityName kosong` atau `blok <edgarSubmission> tidak ditemukan`.

Kalau banyak WARN: ambil satu filing mentah (`https://www.sec.gov/Archives/edgar/data/<CIK>/<ACCESSION>.txt`),
kirim ke gw, parser tinggal disesuaikan. Kalau run gagal dengan "SEC menjawab 403": periksa User-Agent dan jangan naikkan rate
(403 untuk file yang tidak ada sudah ditangani sendiri, lihat bagian "Hari tanpa index" di bawah).
Run akan sengaja gagal bila >50% filing gagal diparse, supaya data jelek tidak ikut dijual.

## Langkah 2: push ke Apify

```bash
npm i -g apify-cli
apify login
apify push
```

Di Console, Actor > Settings > Environment variables: ganti `SEC_USER_AGENT` dengan nama dan email asli lo.
Tanpa itu Actor sengaja berhenti dengan pesan error yang jelas.

## Langkah 3: monetisasi (Pay per event)

- Pakai event bawaan `apify-default-dataset-item` sebagai event utama. Setiap item yang masuk dataset
  otomatis ditagih, jadi kode tidak perlu memanggil charge manual.
- Harga awal saran gw: sekitar $0.005 sampai $0.01 per record. Kompetitor di niche ini dari $0.004
  (leads sederhana) sampai $0.08 (funding tracker dengan pengayaan). Mulai rendah, naikkan setelah ada user.
- **Penagihan sudah terverifikasi benar**: nilai akhir run di Apify (`GET /v2/actor-runs/{id}`) menunjukkan
  `apify-default-dataset-item: 5` untuk 5 item yang di-push lewat REST, dan `apify-actor-start: 1`.
  Angka yang dibaca **di dalam run** (sesaat setelah push) bisa lebih kecil karena platform mencatatnya dengan
  sedikit telat. Jadi selalu cek angka final di detail run di Console, bukan dari log. Log akhir run sekarang
  hanya mencatat jumlah item yang di-push.
- **JANGAN charge manual `apify-default-dataset-item` atau `apify-actor-start`.** Keduanya event synthetic yang
  ditagih platform sendiri. Docs pay-per-event: "you don't need to add extra charging code", dan untuk start event
  "Don't manually charge the event in your Actor code, as it will fail". `ChargingManager` di apify-sdk-js juga
  sengaja tidak memanggil `POST /v2/actor-runs/:runId/charge` untuk event berawalan `apify-`. Charge manual
  berisiko ditolak, atau user tertagih dua kali per item.
- Actor sudah menjaga batas biaya user: sisa budget dihitung dari `options.maxTotalChargeUsd` dan
  harga event, lalu jumlah item dipotong. Untuk harga bertingkat dipakai tier tertinggi (konservatif).

## Langkah 4: listing Store

- Isi title dan description (SEO) dengan kata yang dicari orang: "startup funding", "SEC Form D", "funding leads".
- README.md di root sudah siap dipakai sebagai deskripsi.
- Kategori: Lead generation, Financial data (cek nama persisnya di Console).
- Jadwalkan run harian sendiri sebagai contoh, dan perhatikan tab Issues dari user.

## Perubahan default (versi kualitas data)

Default baru ini **mengubah hasil run dibanding versi sebelumnya**: jumlah item per hari akan turun,
dan user lama yang tidak mengisi field ini akan melihat perbedaan tanpa mengubah input.

- `minOfferingAmountUsd`: default jadi **100000** (sebelumnya 0). Filing dengan jumlah "Indefinite"/kosong
  sekarang **tidak** dibuang (sebelumnya ikut terbuang kalau filter diisi).
- `excludeRealEstate` (baru): default **true**. XML Form D hanya menyimpan sub-tipe industri, jadi yang dicocokkan
  persis adalah sub-tipe grup Real Estate dari Form D resmi: Commercial, Construction, REITS and Finance,
  Residential, Other Real Estate. "Commercial Banking" tidak ikut terbuang.
- `includeRelatedPersons`: default jadi **true**. Hanya nama dan peran, tanpa alamat/telepon.
- `state`: kode non-US EDGAR (mis. `Z4`, `A1`) sekarang ditulis sebagai nama dari daftar resmi SEC
  (`statecodes.go`). Filter `states` cocok ke kode mentah maupun nama itu.
- Log akhir run sekarang menyebut jumlah filing yang tidak lolos filter, dan berapa di antaranya real estate.

Perubahan berikutnya juga **mengubah hasil dibanding versi sebelumnya** (jumlah item turun lagi):

- `requireAmountSold` (baru): default **true**. Filing dengan `totalAmountSoldUsd` = 0 dibuang; nilai kosong/tidak
  diketahui tetap lolos.
- `excludeFunds` sekarang juga membuang filing yang `securityTypes`-nya memuat `pooled-investment-fund`, walaupun
  industrinya bukan "Pooled Investment Fund" (sebelumnya lolos).

## Hari tanpa index (akhir pekan, libur, belum terbit)

- **Terverifikasi (30 Nov 2026):** file yang tidak ada di arsip SEC (mis. `form.20261128.idx`, Sabtu) dijawab
  **HTTP 403**, bukan 404, dengan body XML gaya S3 (dikirim gzip, dibuka otomatis oleh klien Go):
  `<Error><Code>AccessDenied</Code><Message>Access Denied</Message>...</Error>`. Asumsi lama "tidak ada = 404" salah,
  sehingga dulu run gagal di akhir pekan, hari libur, dan saat index hari terakhir belum terbit.
- Sekarang `sec.go` membaca maks 4 KB body 403. Kalau ada `<Code>AccessDenied</Code>`, dianggap "file tidak ada"
  (sama dengan 404). 403 lain (halaman HTML rate limit / "Undeclared Automated Tool", dst.) tetap menghentikan run
  dengan pesan soal `SEC_USER_AGENT` dan batas request, tanpa retry.
- **Akhir pekan dilewati tanpa request** (Sabtu/Minggu menurut waktu New York). Hari itu dianggap selesai dan
  kosong, jadi state bisa maju melewatinya. Window yang isinya cuma akhir pekan mencatat "Tidak ada hari kerja baru".
- **Hari libur dilewati**: index tidak ada pada hari kerja yang bukan hari kerja terakhir window = libur, dicatat
  `YYYY-MM-DD: index tidak ada (hari libur?), dilewati`.
- **Belum terbit**: index tidak ada pada hari kerja terakhir window = belum terbit; state tidak maju dan hari itu
  dicoba lagi di run berikutnya. Kalau ternyata libur, run hari kerja berikutnya akan melewatinya.

## Struktur kode

| File | Isi |
|---|---|
| `main.go` | alur run, jendela tanggal (waktu New York), state, penjaga skema berubah |
| `sec.go` | klien SEC: 5 request/detik, retry, User-Agent, parser index harian |
| `formd.go` | XML Form D menjadi record |
| `apify.go` | penyimpanan: Apify REST dan mode lokal, hitung sisa budget |
| `input.go` | default dan validasi input, filter |
| `statecodes.go` | kode state/negara non-US EDGAR, hasil script dari daftar resmi SEC |
| `*_test.go` | 20-an tes. Sampel XML di `formd_test.go` sintetis |

## Ide v2 (jangan dikerjakan sebelum ada user)

Pengayaan domain website perusahaan, webhook alert, dan filter investor. Itu yang bikin harga bisa naik
seperti kompetitor $0.08, tapi tunggu bukti bahwa ada yang pakai versi dasar dulu.
