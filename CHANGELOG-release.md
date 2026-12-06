Portable – stačí spustit `Spojka.exe`, data se ukládají do složky `Spojka-data` vedle něj. Aktualizace: aplikaci ukonči (tray → Ukončit) a nový `Spojka.exe` dej na místo starého – fronta, servery i nastavení zůstanou.

**Opravy ve v0.3.1**
- FTP: smazání složky, ve které je odkaz (symlink) na jinou složku, mohlo smazat i obsah té druhé složky. Teď se smaže jen samotný odkaz – ať je vybraný přímo, nebo je uvnitř mazané složky. Ostatní typy serverů to netýkalo.

**Novinky ve v0.3.0 – další typy serverů**
- Kromě SFTP (dál výchozí a beze změny) umí Spojka **FTP, FTPS** (explicitní i implicitní), **WebDAV** (Nextcloud, ownCloud, NAS), **S3** (AWS, Backblaze B2, Wasabi, Cloudflare R2, MinIO…) a **SMB** (sdílené složky Windows / NAS). Typ se vybírá v okně serveru.
- U všech typů funguje stahování po segmentech, hlídání výpadků a ticha na lince a navázání tam, kde to skončilo.
- Kontrola souborů podle možností serveru: FTP hashem, když ho server umí (jinak vzorky dat), S3 přes MD5 (ETag), WebDAV a SMB vzorky dat. Co proběhlo, je vidět u souboru jako dosud.
- Nahrávání: SMB jako SFTP (po segmentech, s navázáním); FTP jedním proudem s navázáním; WebDAV a S3 jedním proudem – po výpadku od začátku.
- Server s vlastním (self-signed) certifikátem: Spojka ukáže otisk a po potvrzení si ho pamatuje, stejně jako u SSH klíče. Když se certifikát později změní, nepřipojí se a upozorní.
- Soubory, které už v cílové složce jsou (celé nebo rozstažené), se ověří a dokončí **jako první** – před úplně novými.
- Menu „Práva…“ se ukáže jen u serverů, které práva umí.

**Novinky ve v0.2.7**
- V obou panelech je v patičce vpravo **volné místo** (na disku počítače a na serveru). Během přenosů se obnovuje zhruba každých 10 s a hned po jejich doběhnutí. Když server zjištění volného místa nepodporuje, údaj se neukáže.
- Nahoře ve výpisu je řádek **„..“** (jako v Total Commanderu) – dvojklik na něj otevře nadřazenou složku, není potřeba klikat na šipku. Nejde vybrat ani přenést; Backspace funguje dál.

**Oprava ve v0.2.6 – kontrola dalšího souboru visela**
- Opraveno: když se jeden soubor kontroloval a dostahoval další, kontrola toho dalšího se nespustila, dokud nedostahoval ještě další soubor (a tak pořád dokola; poslední soubor se nezkontroloval nikdy). Kontrola čekala na volné spojení, které ale pokaždé dřív obsadil běžící přenos. Teď má kontrola vlastní spojení a nečeká na přenosy (pořád se kontroluje jen jeden soubor na server).
- Soubor, který čeká, až doběhne kontrola jiného, ukazuje „čeká na kontrolu“ místo „kontroluji“. U kontrolovaného souboru se už neukazuje stará rychlost ani počet spojení.
- Počet spojení u přenosu odpovídá nastaveným segmentům (dřív mohl ukazovat např. 0/9 při 5 segmentech).

**Novinky a opravy ve v0.2.5**
- Spojka si pamatuje naposledy otevřenou složku na serveru (pro každý server zvlášť) a po připojení se do ní vrátí. Když už neexistuje, otevře nejbližší nadřazenou, která existuje (i přes víc smazaných úrovní). Stejně se chová i složka v počítači.
- Lišta fronty (Fronta / Hotové / Chyby, souhrn, ovládání) už nepřeskakuje mezi jedním a dvěma řádky podle toho, co se zrovna přenáší. Na jeden řádek se dá, když se vejde; v užším okně je na dvou, a to stabilně – rozhoduje jen šířka okna.

**Důležitá oprava ve v0.2.3 – přetížení serveru kontrolou SHA-256**
- Opraveno: kontrola hashe (`sha256sum`) mohla na serveru zůstat běžet i po přerušení spojení, časovém limitu nebo restartu aplikace, a každý další pokus spustil nový výpočet. Při delším výpadku se jich nahromadily desítky a server (disk i procesor) se zahltil.
- Na jednom serveru se teď kontroluje vždy jen **jeden soubor najednou**.
- Výpočet na serveru vždy skončí spolu se spojením (výpadek, Stop, zavření aplikace) – nikdy nezůstane viset.
- Starý zapomenutý výpočet téhož souboru (třeba z předchozí verze) se před novou kontrolou ukončí.
- Limit na kontrolu je mnohem štědřejší (10 min + 1 min na každých 120 MB, např. 200 GB ≈ 28 h), aby i obří soubory stihly doběhnout i na pomalém disku. Skutečný výpadek spojení se pozná zvlášť do pár sekund. Navíc tentýž limit hlídá i server sám – po něm výpočet ukončí, i kdyby se o výpadku spojení nedozvěděl.

**Novinky a opravy ve v0.2.2**
- Hotové soubory už nezůstávají dole ve frontě – jsou jen v záložce „Hotové“. Průběh a zbývající čas složky je pořád počítají.

**Novinky a opravy ve v0.2.1**
- Opraveno: pád aplikace zhruba po 25 minutách běhu (sledování okna a ukazatel průběhu na hlavním panelu vyčerpaly systémový limit Windows).
- Ikona v liště je jen při zapnutém „zavírat do lišty“; po vypnutí hned zmizí.
- Opraveno: zavření zaseknutého spojení se v logu hlásilo zavádějícím „soubor na serveru je kratší, než byl“.
- Opraveno: „výpadky N×“ a „navazuji“ se hlásily, i když data tekla – když se nepřipojil jen jeden ze segmentů. Teď je výpadek jen tehdy, když netečou žádná data; nepřipojený segment se tiše zkouší dál (vidět jako „3/5 spojení“).
- Opraveno: během ověřování hashe (u velkých souborů i minuty) se stahovalo o soubor méně – ověřování už místo nezabírá.
- Opraveno: složky „jedna po druhé“ – když první složce dobíhají poslední soubory, volná místa doplní další složka.
- Opraveno: dvojklik na složku ji občas neotevřel.
- Nové: šipka nahoru z disku vede na „Tento počítač“ (disky a známé složky).
- Nové: Nastavení → Přenosy → „Když nejde navázat“ – přepsat / nechat původní a nový uložit jako „název (1)“ / nechat a nahlásit.
- Kompaktnější vzhled: řádek fronty na jeden řádek, menší okraje, méně barev; prázdný pruh u čekajících souborů se neukazuje.
- Opraveno: výpadek spojení přesně během výpočtu hashe už nesníží kontrolu ze SHA-256 na vzorky.
