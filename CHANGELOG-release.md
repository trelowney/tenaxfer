Portable – stačí spustit `Spojka.exe`, data se ukládají do složky `Spojka-data` vedle něj. Aktualizace: aplikaci ukonči (tray → Ukončit) a nový `Spojka.exe` dej na místo starého – fronta, servery i nastavení zůstanou.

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
