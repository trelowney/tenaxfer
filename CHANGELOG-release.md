Portable – stačí spustit `Spojka.exe`, data se ukládají do složky `Spojka-data` vedle něj.

**Novinky ve v0.2.0**
- **Znovu stažená složka se doplní, ne zdvojí:** soubory, které v cíli už jsou, se ověří (SHA-256 / MD5 / vzorky dat) – sedí → nic se nestahuje; rozstažené se navážou od konce (po kontrole, že konec sedí se serverem); nesedící se stáhnou znovu. Funguje i pro nahrávání.
- Kontrolní součet i na serverech bez `sha256sum` (shasum, openssl, MD5, jinak velikost + vzorky dat)
- Před stažením kontrola volného místa na disku a datového limitu
- U souborů a složek počet výpadků a jejich celková délka; graf rychlosti za 5 minut (výpadky červeně)
- Průběh na ikoně v hlavním panelu Windows a v titulku okna
- Porovnání panelů (jen tady / jiná velikost / stejné), oblíbené a nedávné složky
- Průměrná rychlost a zbývající čas z průměru (soubor, složka i celá fronta – jako JDownloader)
- Šetrné k procesoru: okno se překresluje max. 1× za sekundu a jen to, co se změnilo; schované okno a nečinný program nedělají nic
- Hledání ve frontě, „Spustit hned“, „Přenést znovu“
- Oprava: rozbalená složka ve frontě nefungovala správně

Pokud už máš v0.1.0: Nastavení → Přenosy → „Soubor už existuje“ přepni na „ověřit a navázat“.
