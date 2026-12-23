# 仕組み

[English](design.md) | [README](../README.ja.md)

このドキュメントは、go-treeshake が何をどう判断して削っているかの詳細です。使い方は [README](../README.ja.md)、検証の方法と結果は [verification.ja.md](verification.ja.md) を参照してください。各変換は既定で有効で、`-no-fmt` などで個別に止められます（`-fips-inits` だけはオプトイン）。本文中の `-template` や `-reflect` は、それぞれの変換の名前として使っています。

本文中のサイズは、開発中に Go 1.27.1（linux/amd64）で測った例です。Go のバージョンごとの検証結果（Go 1.27.5、Go 1.28rc1）は
[verification.ja.md](verification.ja.md) にあります。

## 全体の流れ

```
             ┌──────────────── 1. 解析用リンク ────────────────┐
go build ──▶ │ -toolexec で cmd/link をパッチ版に差し替え         │──▶ 完全な到達グラフ
             └──────────────────────────────────────────────────┘    (シンボル, サイズ, 全リロケーション, ルート)
                                   │
   2. live = ルートから「init 関数を経由せずに」到達できるもの
      dead var = 到達はしているが live でないパッケージ変数（init からしか触られていない）
                 （//go:linkname で名前が付いた変数は除く: リンカシンボル名は linkname 先の名前で、
                  それを読むコード（purego の fakecgo なら runtime や syscall）は解析から見えない）
                                   │
   3. 初期化単位ごと（var の初期化式 1 つ / func init 1 つ）に SSA 上で副作用解析
      ・書き込むグローバルがすべて dead var（または無害と分かっているもの）
      ・システムコール、自分で作っていないチャネルの操作、解決できない動的呼び出しがない
      ・書き込む変数を、残す側の初期化コードが読んでいない（不動点で反復）
                                   │
   4. -overlay でソースを書き換え: `var X = expr` → `var X T`、`func init(){...}` → 空
                                   │
   5. 再リンクして事後検証（健全性の要）:
      初期化子が書き込む未使用変数がまだバイナリに残っていれば = 誰かが参照している → 差し戻し
                                   │
   6. 新たに dead になったものがあれば 1 に戻る。最後に標準ツールチェーンで最終ビルド
```

### なぜパッチ版リンカなのか

既存の `-ldflags=-dumpdep` は「最初に見つかった親」しか出さない全域木なので、
「init 経由でしか到達しない」は判定できません。`cmd/link/internal/ld/deadcode.go` の 2 か所に
フックを入れ、デッドコード除去後に全エッジを書き出すようにしました（`internal/toolchain`）。
GOROOT のソースから `go build -overlay` でビルドするため、ツールチェーンと必ず一致し、
出力形式（ELF/PE/Mach-O/wasm）に依存しません。最終成果物は**標準のリンカ**で作ります。

なお Go コンパイラ自身も、副作用のない大きな map の初期化に限って同じことをしています
（`map.init.N` への弱い参照。`cmd/compile/internal/staticinit`）。go-treeshake はこれを
任意の型・関数呼び出しを含む初期化式と `func init` に一般化したもの、と言えます。

### 決定論的な部分と「知識」の部分

決定論的なロジックだけでは足りないので、役割を次のように分けています。

* **決定論**（`internal/purity/effects.go`）: SSA 上のフロー非依存・フィールド非依存の points-to 風
  効果解析です。関数ごとに「書き込む / 読むグローバル」「書き込む引数」「呼び出す関数値引数」を要約し、
  クロージャや `sync.Once.Do(f)` の f のような高階呼び出し、interface 呼び出し（実行時型に限った CHA）も扱います。
  さらに次も解決します。
  * functional options（`New(opts ...Option)` が各 `opt` を呼ぶ）: 呼び出し側の可変長引数から解決。`WithN(1)` のように
    ファクトリが作るオプションも含む
  * イテレータ（`for x := range seq(t)`）: `seq` が返すクロージャを、その呼び出しの引数で解析する
  * 非公開フィールドに入った関数（`l.resolve()`）: 実行されうるコード（バイナリにある関数と、そこから参照されるもの）が
    そのフィールドに格納する値を呼び出し先とする。リフレクションは非公開フィールドを書き換えられない
  * goroutine とチャネル: `go f()` は呼び出しと同じ効果。送信・受信・close はチャネルを変えるので、単位自身が作った
    チャネル（または未使用の状態）に対してだけ許す。受信した値はどこを指してもよいものとして扱う
  * ポインタを持てない値は何も指さない（`(float64, error)` から取り出した `float64` は error の指す先を指さない）
* **知識ベース**（`internal/purity/knowledge.go`）:
  * 無害なグローバル: `sync` のプール、`fmt.ppFree`、reflect / godebug / unique のキャッシュ、runtime の内部状態
  * 本体を解析しない関数: runtime、atomic、reflect、Mutex など
  * システムコールの入口（`syscall.Syscall*`、`RawSyscall*`、`x/sys`、`syscall/js`、wasip1 の import）は
    観測可能な効果として扱う。ただし読むだけのもの（`Fstat`、`Getrlimit` など）は許可する
  * `os.NewFile` は「既存の fd を包むだけで、*File を使わなければ観測できない」
  * `sync.runtime_registerPoolCleanup` は GC フックの登録なので残す
  * **fmt のモデル**: `Sprintf`/`Errorf` 系は、呼び出し箇所で可変長引数の中身を SSA から復元し、
    実際に呼ばれうる `String`/`Error`/`Format` メソッドだけを解析する（fmt 本体は interface 呼び出しの塊なので、そのままでは解析できない）
  * **遅延初期化**: グローバルな `sync.Once` での `once.Do(f)` が f の中で行うパッケージ状態への書き込みは、
    キャッシュとして無害とみなす（必要になった人が同じ Once を通して作り直す）。I/O などは従来どおり不可
  * panic でしか終わらない基本ブロックの効果は無視する（正常完了後に観測されないため）。代わりに、
    検証目的の panic には警告を付けてユーザーに判断を委ねる
  * タイムゾーンの遅延読み込み（`time.Date` などから `/etc/localtime` を読む）は観測できない
  * fmt が interface 経由で呼ぶ `Error`/`String`/`Format` は、慣習として副作用を持たない
  * クロージャが捕捉した関数値の呼び出しは、クロージャを作る側で解決する
* **事後検証**（`analyze.go`）: 初期化子を消したあと、その初期化子が書き込む未使用変数（自分の変数だけでなく、
  他パッケージのカウンタや登録先も含む）がすべてバイナリから消えたかを確かめます。削除を予測する解析が見落としても、
  リンカが「参照が残っている」と言えば差し戻します。
  関数値として登録されたデコーダ（`image.RegisterFormat`）、interface 経由のメソッド、不透明な関数の中の読み取りなどを
  実際にここで捕まえています（imagedemo で 16 件、httpjson と cli で各 1 件）。

判定理由は `go-treeshake analyze -v` か `-json report.json` で全件見られます。例:

```
false syscall: func init #0 (rlimit.go) effects not analyzable: ... system call syscall.RawSyscall6
false sync: func init #0 (pool.go) effects not analyzable: calls sync.runtime_registerPoolCleanup: registers GC hook
false crypto/x509: var oidSignature... is read by kept initializer (crypto/x509: var signatureAlgorithmDetails)
revert image/gif: var errTooMuch: image/gif.errTooMuch still referenced by image/gif.(*blockReader).close
```

## runtime の削減（`-runtime`）

空のプログラム（`func main() { print("hello") }`）でも 1.90MB あり、その大半が runtime です（コード 430KB、データ 474KB、
関数表 `.gopclntab` 538KB の多く）。runtime の機能ごとに「そこからしか到達しないバイト数」を測ると、使わなければ
要らないはずのものが残っていました。

| 機能 | そこからしか到達しない量（シンボル） | 有効にする手段 |
|---|---:|---|
| 実行トレーサ | 53.6KB | `runtime/trace`（`runtime.StartTrace`） |
| CPU プロファイラ | 12.9KB | `runtime/pprof`（`runtime.setcpuprofilerate`） |
| cgroup 対応 | 12.2KB | 常に動く（コンテナの CPU 制限から GOMAXPROCS を決める） |
| GODEBUG の解析 | 4.8KB | 常に動く |
| デバッガからの関数呼び出し | 4.6KB | delve の `call` |

トレーサと CPU プロファイラは、有効化する関数を誰も呼ばなければ絶対に動きません。それでも残るのは、スケジューラや
シグナルハンドラに `if traceEnabled() { ... }` のようなフックが静的に入っているからです。`-runtime` は、最終バイナリの
グラフで有効化関数（`runtime.StartTrace`、`runtime.setcpuprofilerate`）が存在しないことを確かめたうえで、フックの条件を
overlay で定数 false にします（`trace.enabled` を読む関数を `false && trace.enabled` に、`sigprof` 冒頭の `prof.hz == 0`
判定を `true || ...` に）。これでコンパイラがフックを消し、リンカがサブシステムごと落とします。動作が変わるのは
「到達できないコード」だけです。

| | 元 | `-runtime` |
|---|---:|---:|
| 空のプログラム | 1,895,823 | **1,730,805（-8.7%）** |
| 空のプログラム（`-ldflags="-s -w"`） | 1,220,768 | **1,114,272（-8.7%）** |
| `_ "net/http"`（`-runtime -fips-inits`、`-s -w`） | 3,600,647 | **1,392,903（-61.3%）** |
| `runtime/trace` を使うプログラム | 2,422,031 | 2,307,869（トレーサは残し、CPU プロファイラだけ削除。トレースも正常に取れる） |

テストバイナリには適用しません（`go test -trace` があるため）。cgroup 対応・GODEBUG・デバッガ呼び出しは、消すと
実行時の振る舞い（コンテナでの GOMAXPROCS、`GODEBUG` 設定、delve の `call`）が変わり、得られるのも合わせて 20KB 程度
なので、実装していません。

環境変数について: プログラムが環境変数を読まなければ、`syscall.envs`（runtime から受け取る写し）、`syscall.copyenv`、
`os.Args` の初期化は、通常の初期化子削除で既に消えます（hello の縮小版から無くなっていることを確認済み）。残るのは
runtime 自身の `runtime.envs`（起動時に全環境変数を文字列にコピーする）で、runtime が `GODEBUG`、`GOGC`、`GOMAXPROCS`、
`GOMEMLIMIT`、`GOTRACEBACK` を読むために必要です。必要な時だけ生の envp を走査する形にもできますが、サイズは変わらず、
起動時の数 KB のコピーが減るだけなので、手を入れていません。

ほかに測ったもの: `-ldflags="-s -w"`（DWARF とシンボル表）は空のプログラムで 675KB（35%）減り、go-treeshake と併用できます。
`-trimpath` は 4KB しか変わりません。

## fmt の特殊化と Unicode DB について

「`fmt.Println` の引数が英数字だけなら Unicode DB を引き込まないようにしたい」という観点から、まず実測しました。

* hello world に入っている unicode / strconv の表は合計 **約 4KB** しかありません。中身は fmt の `%U`/`%q` 経路
  （`fmt.(*fmt).fmtUnicode` → `strconv.IsPrint`）と、runtime の panic で浮動小数を表示する経路（`pow10Tab`）です。
  大きな Unicode 表（`unicode.Categories` など）は、`unicode.IsUpper` / `strings.ToUpper` / `regexp` を使ったときに初めて入ります。
* 本当に重いのは **fmt + reflect + internal/fmtsort そのもので、約 291KB（hello の 12.4%）** でした
  （`go-treeshake diff` で、fmt を使わない同等のプログラムと比べた値）。

fmt の printer は全 verb を 1 つの関数群で処理するので、リンカは `%U` の経路だけを捨てることができません。
そこで fmt の特殊化は、メインモジュールの呼び出しのうち次の条件を満たすものを、
`strconv.Append*` を直接使うコードに書き換えます（`internal/fmtspec`）。

* 書式が定数で、verb が `%v %s %d %t %q %%` だけ（フラグ・幅・精度なし）
* 引数が `String`/`Error`/`Format`/`GoString` メソッドを持たない基本型（名前付きの型も可）
* `Print`/`Println`/`Printf`/`Fprint*` は戻り値を使っていない文に限る。`Sprint*` と `Errorf`（`%w` なし）は式の中でも可

対象は `Println`/`Print`/`Printf`/`Sprint*`/`Fprint*`/`Errorf` です。区切りの空白や `float32` の表示も fmt と同じ規則で再現していて、
NaN/±Inf/-0/最大値・最小値を含む `testdata/fmtcases` で 1 バイトも違わないことを確認しています。
プログラム全体で fmt が不要になれば（hello なら）、fmt・reflect・Unicode 表がまとめて消えて **-13.6%** になります。
一方で、標準ライブラリ自体が fmt を使っている場合（net/http など）は効果が小さく、cli ではかえって数 KB 増えました（-5.55% → -5.50%）。
そのため既定では、fmt が丸ごと消える見込みのときだけ適用します（cli では自動で見送り、理由を表示します）。`-fmt` で常に適用できます。

**Unicode DB を外部ファイルにしてプログラム間で共有する案**について: Go の表は `*RangeTable`（スライスを含むポインタ構造）として
静的に初期化されているので、そのまま共有ライブラリには出せません。現実的な道筋は、

1. overlay で `unicode` の表を「初回アクセス時に mmap したファイルから復元する」実装に差し替える
   （`unicode.Is(tbl, r)` の呼び出し側は変えずに、表を遅延ロードされるポインタにする）
2. 表の直列化形式（ソート済みの範囲配列）を定義し、`/usr/share/go-unicode/<version>.bin` のように配置する

の組み合わせです。go-treeshake の overlay の仕組みで実装できますが、現時点では測定と設計だけで、実装していません。
（`-linkshared` は現行の Go では事実上使えません。）

## text/template の特殊化（`-template`）と「MB 単位で太る」問題

fmt を少しリンクしただけで MB 単位で太るように見える原因を測ったところ、fmt の switch に残る未使用機能は
数十 KB しかありませんでした（hello で `printValue` 23KB、`%q`/`%U` 9.5KB など）。MB 単位の主因は
**`reflect.Value.MethodByName(非定数)`** でした。これが 1 か所でも到達可能だと、リンカは
「interface に入りうる全型の exported メソッド」を全部残します。text/template の `evalField` がこれに当たり、
cli では 898KB（18%）がこのせいでした。

コンパイラは `MethodByName("定数")` には `R_USENAMEDMETHOD`（その名前のメソッドだけ残す）を出します。
そこで `-template` は、プログラム中で到達可能なテンプレート生成をすべて調べ、名前を集めます。

* `Parse(定数)`、`Parse(//go:embed の string/[]byte)`、`ParseFS(embed.FS, 定数パターン)`、`Delims(定数, 定数)` は解析できる
* パターンが実行時に決まる `ParseFS(embed.FS, path.Join("templates", name))`（`tmplfs`）も解析できる。再代入されない
  embed.FS の中身はビルド時に固定なので、埋め込まれた全ファイル（`"prefix/" + x` ならその prefix 以下）が、パターンが
  選びうるファイルの上界になる（余分なファイルは名前を増やすだけ）。この経路でだけ選ばれ、テンプレートとして
  パースできないファイルは、`ParseFS` がそこで失敗して何も定義しないので飛ばす。どちらも `note:` で表示する
* そうした embed.FS の `fsys.ReadFile(name)` か `fs.ReadFile(fsys, name)` から 1 回だけ代入された `b` に対する `Parse(string(b))`
  （`tmplread`）も解析できる。`name` が定数ならそのファイル、そうでなければ埋め込まれた全ファイルを上界とする（テンプレートでない
  ファイルは同様に飛ばす）
* `ParseFiles`、`ParseGlob`、`AddParseTree`、実行時文字列の `Parse`、`Parse` のメソッド値などが 1 つでもあれば、
  理由を出して適用しない（`tmpldyn` がその例）

解析できた場合は、`text/template/parse` でフィールド・メソッド位置の識別子を集め、`exec.go` の
`ptr.MethodByName(fieldName)` を、それらの名前だけの `switch` に overlay で差し替えます（html/template も
実行は text/template なので同じ）。テンプレートに現れない名前は「メソッドなし」になりますが、
テンプレートに現れない名前で `evalField` が呼ばれることはないので、挙動は変わりません。

ビルドの最後には、非定数の Method/MethodByName を呼ぶ関数がまだ残っていれば `note:` として表示します
（他のライブラリが原因で効果が出ないときの手がかりになります）。

## リフレクションの全メソッド保持（`-reflect`）

非定数の `reflect.Value.Method(i)`/`MethodByName(name)`/`reflect.Type.Method(i)` が 1 か所でも到達可能だと、
リンカは「interface に入りうる全型の exported メソッド」を残します。text/template は `-template` で原因そのものを
消せますが、net/rpc（`rpc.Register` は受け取った型のメソッドを `Type.Method(i)` で列挙する）や、同種の外部ライブラリは
名前が静的に分かりません。`-reflect` は代わりに「そこに届きうる型」を求め、リンカがその型のメソッドだけを残すようにします。

1. **起点の特定**: パッチ版リンカが、全保持でしか残らなかったメソッドに印を付けて書き出す。それを除いて到達できる
   起点だけを「根本原因」として扱う（`reflect.Value.Method` 自身や json/v2 の昇格ラッパーなどは巻き添えとして除外）。
2. **前向きの型の流れ**（`internal/reflflow`）: SSA 全体で、interface・`reflect.Value`・`reflect.Type` に入りうる
   具体型を伝播する VTA 風の解析。フィールド単位・要素型単位・グローバル・ローカルセルでメモリを区別し、
   アドレスが漏れたセルだけを型単位のセルにつなぐ。interface 呼び出しは受け手に届いた型からその場で解決し、
   戻り値はタプル要素ごとに区別する。reflect 自体は解析せずモデル化する（`TypeOf`/`ValueOf` は型を素通し、
   `Elem`/`Field`/`New` などは構造的な閉包、`Set` 系は受け手の型のセルへ書き込み）。
   対象はリンク後のバイナリに残る関数と、そこから静的に呼ばれる（インライン化された）関数。型の集合はビット集合で、
   ワード単位で伝播する。また、伝播のたびに流れの辺の閉路にあるノードを 1 つにまとめる（不動点では同じ型を持つため）。
   大きなプログラムでは、何千ものノードがほぼすべての型を持ちます（interface のフィールドが共有セルに届く集約型への
   ポインタ）。これで rpcdemo の解析は同じ許可リストのまま 7 倍速くなり、cmd/compile（8.6e7 個の事実、8 秒）と
   `-no-template` の bacon（3 分）でも最後まで終わるようになりました。以前はどちらも上限の 3e7 個（マップで約 2 GB）を
   超えていました。上限は 1e9 個になりました（1 個あたり約 2 ビット）。
3. **後ろ向きの出どころ検索**: 起点の受け手から定義を遡り、`reflect.TypeOf(x)`/`ValueOf(x)` を経て
   `MakeInterface(x)`（x の静的型が確定する点）まで辿る。`PointerTo`/`Elem`/`Indirect`、引数・戻り値・フィールドへの
   書き込み元も辿る。辿れない所（コード上でアドレスが漏れたセルなど）では 2 の結果に戻し、「不正確」と明示する。
   net/rpc の例では、前向きだけだと 2,096 型（汚染されている）なのが、後ろ向きで正確に 6 型
   （`main.Arith`、`main.Echo` とそのポインタ）になる。
4. **リンク**: 最終リンクにパッチ版リンカを使い、全保持の対象を許可リストの型に限定する。許可されない型も
   メソッドの**型記述子**だけは残すので、リフレクションから見て壊れた型にはならない。

安全網:

* 許可リストの漏れで消えたメソッドが呼ばれると、ランタイムは次のメッセージで止まる
  （`runtime.unreachableMethod` の文言を overlay で差し替え）:
  `unreachable method called: the method was probably dropped by go-treeshake's reflection allowlist; add its receiver type to reflect_extra_types ...`
* `go-treeshake reflect-trace ./cmd/app -- 引数` は、reflect の `Method`/`MethodByName` に計測を入れたバイナリを作って実行し、
  実際に引かれた型を記録する。プランの静的結果にない型は `reflect_extra_types` に追記される。
  rpcmiss（`reflect.Value.Set` で登録する例）で、静的に漏れた `*main.Hidden` をこれで補えることを確認済み
  （現在は `Set` もモデル化したので、静的解析だけでも拾える）。
* プランには根本原因ごとの型の一覧、正確かどうか、前向き解析の上限が `reflect_triggers` として出る。

既知の限界: 後ろ向き検索は、コード上でアドレスが取られていないセルへのリフレクションや unsafe 経由の書き込みを
考慮しない（そのため上の安全網を用意している）。`reflect.Type.Methods()` などのイテレータは、呼び出し箇所の受け手に
帰属させる。

## 同一コードの畳み込み（`-icf`）

コンパイラは、機械語がまったく同じ関数を多数出力します。`defer` ごとのラッパー（`F.deferwrap1`。大きなプログラムでは同じものが
706 個）、同じ形の型で実体化したジェネリック関数、メッセージ型ごとに生成されるアクセサやマーシャリングなどです。リンカはそれらを
すべて残します。パッチ版リンカでは、デッドコード除去の最後に次を行います（`gotreeshakeICF`）。

* **等しくなければならないもの。** コード、リロケーション（オフセット、サイズ、種類、加数）、引数とフレームのサイズ、funcID と
  フラグ、フレーム表（pcsp）、runtime が使う pcdata と funcdata（スタックマップ、スタックオブジェクト、unsafe point、open-coded
  defer）が等しく、リロケーション先がすべて同じシンボルか、それ自体も畳まれる関数であること。最後の条件は分割の細分化で求めます。
  内容のハッシュからクラスを作り、参照先のクラスが一致するまで分け直します。行番号表、インライン木、引数の情報は比べません。
  トレースバックの表示が変わるだけだからです。
* **対象外。** runtime とその低レベルのパッケージ（リンカや runtime が名前で探す関数がある）、FIPS 140 モジュールとそこから参照される
  関数（リンクされたとおりのコードが検査される）、特殊な funcID、cgo の export。amd64 と arm64 の実行ファイルだけ（共有ライブラリ、
  プラグイン、動的リンクは対象外）。外部リンクでは、ホストのリンカに渡すリロケーションはシンボルテーブルのシンボルを指すが、
  畳まれた関数はそこにエントリを持たない。そこで `extreloc`（cmd/link/internal/ld/data.go）を包み、残した関数（同じアドレス）を
  指すようにする。
* **方法。** 畳まれる側の関数は到達可能なまま残し、それへの参照も書き換えません。書き換えるには参照元を外部シンボルに変換する
  必要があり、オブジェクトファイルのフラグが失われます（itab が itab として配置されなくなる、型記述子が typelinks から外れるなど。
  最初の実装はこれを行い、`rpcdemo` が「*reflect.rtype, not *reflect.rtype (types from different scopes)」で失敗しました）。代わりに、
  `linksetup` の後で関数リストから外し（コード、関数テーブルのエントリ、デバッグ情報を持たない）、`textaddress` の後で残す関数の
  アドレスとセクションを与えます（`gotreeshakeICFAlias`）。これで参照はすべてそこに解決されます。畳まれる側だけが使うメタデータは
  配置しません。トランポリンが必要なほどテキストが大きい場合、その時点でアドレスが決まっていない関数への呼び出しにはトランポリンが
  入りますが、それも残す関数に解決されます。

このため最終ビルドは常にパッチ版リンカを使います。解析のラウンドでは畳みません。測定（darwin/arm64、Go 1.27.3、`-no-icf` との比較）:

| プログラム | バイナリ（`-no-icf`） | 畳んだ関数 | 小さくなった量 |
|---|---:|---:|---:|
| cli | 3.56 MB | 129 | 40 KB（1.1%） |
| rpcdemo | 4.37 MB | 157 | 75 KB（1.7%） |
| httpjson | 9.72 MB | 524 | 196 KB（2.0%） |

## サードパーティのモジュール

go コマンドは `GOMODCACHE` 内のファイルの overlay を許しません。そこで go-treeshake は解析の前にビルドに含まれるパッケージ
（`go-treeshake test` ではテストするパッケージの分も）を列挙し、module cache から来るものを
`<ユーザーキャッシュ>/go-treeshake/mods/<module>@<version>/` にコピーします（モジュールのバージョンは不変なので、全実行で共有）。
バージョン指定の `replace` を足した別の `go.mod`（`-modfile`。手元の `go.mod`・`go.sum` は変更しない）でビルドをコピーに
向けると、コピーは自分のコードと同じように書き換えられます。そのうえで `-toolexec` のシムがコピーの痕跡を消します。

* コンパイラとアセンブラの `-trimpath` の書き換えで、ファイル名を module cache のもの（`-trimpath` 時は `module@version`）に
  戻す。panic、`runtime.Caller`、DWARF には通常と同じパスが出る
* リンカに渡るモジュール情報（importcfg の `modinfo`）を元に戻す。各依存は replace なしで、バージョンと `go.sum` の
  チェックサム付きで記録される

このため `go version -m` と `runtime/debug.ReadBuildInfo` の内容は通常のビルドと完全に同じです（`scripts/verify-deps.sh` で
プログラムの出力と合わせて確認）。ビルドキャッシュのツール ID には go-treeshake 実行ファイルのハッシュを含め、通常のビルドの
オブジェクトと混ざらないようにしています。ワークスペース、明示的な `-mod`/`-modfile`、vendor の場合は何もしません。
`-no-deps` で無効にできます。

リンカはシンボル名の中のパッケージパスをエスケープします（`gopkg.in/yaml.v3` は `gopkg.in/yaml%2ev3`）。グラフを読むときに
これを戻すようにしました。以前はこうしたパッケージの変数がバイナリに無いように見え、使われているのに削除されることがありました
（go-treeshake 自身に `go-treeshake test` をかけて発見。プランファイルの書き出しに yaml.v3 を使っているため）。

## プランファイル（オプトアウト）

全自動に任せたくない場合のために、削除候補をすべて YAML に書き出し、項目ごとに止められるようにしました。

```yaml
# (testdata/tmpl で linux/amd64 と js/wasm の 2 回実行した結果から抜粋)
fmt: false
template: true
initializers:
  - id: 'main: var unusedRE'
    action: remove            # 既定は remove。keep にすると残す
    file: main.go:68
    warnings:
      - 'may panic: calls regexp.MustCompile'
    targets: [js/wasm, linux/amd64]
  - id: 'os: var Stdin'
    action: remove
    file: $GOROOT/src/os/file.go:72
    targets: [js/wasm, linux/amd64]
not_removable:                # 毎回再生成。残した理由の説明
  - id: 'encoding/base32: var HexEncoding'
    reason: 'encoding/base32.HexEncoding is read by kept initializer (encoding/json/v2: var encodedLenBase32Hex)'
```

* `go-treeshake plan` で書き出し、`go-treeshake build -plan go-treeshake.yaml` でそれに従います。新しく見つかった候補は
  `remove` で追記し、ユーザーが書いた `keep` は保持します。id で突き合わせるので、複数ターゲットで共用できます。
* `fmt:` / `template:` / `reflect:` / `runtime:` は、コマンドラインで明示的に選んだときだけプランに保存されます。優先順位は「コマンドラインで明示したフラグ > プランファイル > 既定値」です。
* 自分のコードでは、宣言の上に `//go-treeshake:keep` と書けばオプトアウトできます（公式ならビルドコメントで行う部分に相当）。
* `warnings` は「起動時の検証をしている」初期化子に付きます。初期化子の中で直接 `panic` しているものと、
  `Must*` 系（`template.Must`、`regexp.MustCompile` など）を呼ぶものです。消すと、不正な定数でも
  panic しなくなります。ライブラリ奥深くの偶発的な panic（負の長さなど）は対象外です。
* 残した側の判断も含めて、すべての決定は `not_removable` に理由付きで残ります。
* リフレクションの許可リストを使うと、`reflect_extra_types`（手で追加する型）と `reflect_triggers`（毎回再生成）が加わります。
* `go-treeshake plan` は（テンプレートの特殊化を適用したとき）、残す名前ごとの追加コストを、名前を 1 つずつ外して
  リンクし直した差で測り、`template_name_costs` に書きます（数百バイトのぶれはリンク時の配置揃えによるもの）。

## 何がバイトを残しているか（`bloat`）

グラフのダンプには、到達可能な全シンボルのサイズと全リロケーションがあるので、「これが参照されなければ何が
消えるか」をビルドし直さずに答えられます。`bloat` は、リンカのルートの上に仮想ルートを置いて支配木を求めます
（Cooper, Harvey, Kennedy の反復アルゴリズム）。シンボルの retained size は、自分のサイズと、それが支配する全
シンボルのサイズの和です。パッケージの retained size は、パッケージの外から一切参照されなくなったときに到達
できなくなる量です（パッケージごとに 1 回の到達可能性探索を並列に行う）。weak リロケーションは参照先を残さない
ので辿りません。関数のメタデータ（pc テーブル、`gclocals·…` やスタックオブジェクトなどの funcdata）は、リンカが
リロケーションではなく関数の補助（aux）シンボルとして到達可能にするので、ダンプに `aux` の辺として記録し、関数と
一緒に数えます（これがないと testdata/cli の 0.89 MB が参照元なしに見えた）。bss はファイル上の場所を取らないので 0 と数えます。

リフレクションによる全メソッド保持は辺ではないので、それだけで残っているメソッド（ダンプの `R`）と、それらだけが
保持する量を別に表示します。テンプレート名ごとのコストは、従来どおり `go-treeshake plan` が実際にビルドして測ります
（`template_name_costs`）。

これは wasmshake の `bloat`（wasm 向けの twiggy 風支配木）から取り入れました。wasmshake の大きな削減は、プロファイル
実行で通らなかったコードを消す（通ったらトラップで止める）ことによるもので、go-treeshake はそれをしません。静的な手法は
Go のバイナリではすでに足りています。インターフェース経由の呼び出しはリンカがメソッド名とシグネチャで絞っていて、wasm の
データセクションはゼロの連続をすでに省いています。

ほかの案はグラフで測りました（go-treeshake の出力、darwin/arm64。`bloat` が数えるシンボルのバイト数に対する割合）。

| 案 | hello | cli | httpjson | rpcdemo | bacon |
|---|---:|---:|---:|---:|---:|
| 同一コードの畳み込み（pc 相対の即値を伏せてコードが同じで、リロケーション先も同じ関数。その関数だけのメタデータ、関数テーブルのエントリ、名前を含む） | 0.2% | 1.5% | 2.9% | 1.9% | 3.8%（1.1 MB） |
| 初期化子のビルド時評価（init 関数と、それだけが呼ぶものが消える。init が格納したものは参照されたまま残る） | | 1.6% | 1.2% | 11.7%（下記の修正前） | 2.9% |
| メソッドテーブル経由でしか届かず、VTA の呼び出しグラフにないメソッド（x/tools の `callgraph/vta`。リフレクションはモデル化しないので上界） | | 2.0% | 4.1% | 2.2% | 3.5%（1.0 MB） |

畳み込みで見つかるのはほとんどがコンパイラが生成する `deferwrap`（bacon では 112 バイトの同じ本体が 706 個）と protobuf の
アクセサで、トレースバックや `runtime.FuncForPC` の関数名が変わります。rpcdemo のビルド時評価の大きな値は、解析の不正確さ
でした。`net/rpc: var debug`（`template.Must(...Parse(debugText))`）が「strconv.ErrSyntax に書き込む」として残っていました。
`(*NumberNode, error)` を返す呼び出しの結果がまとめて扱われ、ノードがエラーを指しうるように見えていたためです。要約は結果ごとに
直接指すものを記録するようにし（`RetParamAt`、`RetGlobalsAt`、`RetGlobalsDeepAt`）、呼び出し先が作ったオブジェクト経由でしか
届かないものは、結果ごとの fresh なオブジェクト（引数から届くものを保持する）で表します。rpcdemo は -48.6% から -54.0% になりました。

## バイナリ単体で何ができるか（`inspect` / `patch`）

ソースがなくても、次のことはできます（`internal/binfmt`）。

* ELF / PE / Mach-O: シンボル（サイズのない形式は次のシンボルまでの距離で補う）、`go:main.inittasks` と
  `go:runtime.inittasks` から **init の実行順と関数** をデコード（PIE は `R_*_RELATIVE` を解釈）
* 参照グラフの復元: amd64 は x86asm による RIP 相対参照と call、arm64 は ADRP+ADD/LDR/STR、ADR、BL/B、リテラルロード、
  データ領域はポインタのスキャン。そこから「init 関数を通らないと到達しないバイト数」を init 関数ごとに推定します
* wasm: name セクションから関数名、code セクションから関数サイズ、命令列をデコードして `call` グラフを作り、同じ推定をします
  （wasm のデータにはシンボルがないので、データは合計のみ）
* `patch`: 指定した init 関数の inittask スロットを、既存の空関数（`runtime.mapinitnoop` など）に向け直します。
  他の init の順序とリロケーション（PE のベースリロケーション、ELF PIE の RELA、Mach-O の rebase）はそのまま保たれます。
  ELF・PIE で実行して確認済み。chained fixups を使う Mach-O と wasm は未対応です

ただし、**ファイルを小さくするのはバイナリ単体では無理**です。リロケーション情報なしではコードやデータを詰め直せません。
`patch` で減るのは起動時の仕事とアロケーションだけです。また、型記述子のメソッドテーブルのような 32bit オフセットの参照は
復元していないので、`inspect` の推定は診断用です（判定には使っていません）。サイズを減らすには `go-treeshake build` を使います。
`.s` 出力は使っていません。コンパイラのオブジェクトをリンカが読んだ後のグラフのほうが、正確で手間も少ないためです。
実行時プロファイルとしては `GODEBUG=inittrace=1`（`go-treeshake inittrace`）で効果を確認しています。

## 安全性と限界

* 健全性の柱は 2 つです。**副作用解析**（消してよいか）と、**リンカによる事後検証**（消した変数が本当に未参照か）。
  後者は、リロケーションに現れる参照（関数値、interface、linkname、アセンブリ）をすべて含みます。
* 残るリスク:
  * 知識ベースの「不透明」「無害」という仮定が誤っている場合
  * panic する初期化子を消すと、panic しなくなる（壊れたプログラムが起動するようになるだけですが、振る舞いは変わります）
  * unsafe でアドレスを計算して読むコード
* 次のものには触りません: runtime、`internal/runtime/*`、cgo で処理されたファイル、FIPS 140 モジュール（`-fips-inits` で許可）、
  `-no-deps` のときの module cache にある依存パッケージ（Go が overlay を許さないため。vendor すれば対象になる）。
  `-exclude` で除外を追加できます。
* 最終成果物は通常は標準のツールチェーンで作りますが、リフレクションの許可リストを使うとき（`-reflect-allow` を含む）だけ最終リンクに
  パッチ版リンカを使います（GOROOT のソースから作る、許可リストの判定が 1 か所増えただけのもの）。
* 生成した overlay は `-work` ディレクトリに残ります（`overlay.json` と書き換え後のソース）。差分をレビューできます。

## レイアウト

```
cmd/go-treeshake          CLI（toolexec のシムを兼ねる）
internal/toolchain    パッチ版リンカのビルドと go build の実行
internal/graph        到達グラフ、live / dead var の判定、支配木と retained size（bloat）
internal/purity       SSA 効果解析と標準ライブラリの知識ベース
internal/analyze      反復・書き換え・事後検証のパイプライン
internal/fmtspec      fmt 呼び出しの特殊化
internal/tmplspec     text/template の MethodByName 特殊化
internal/reflflow     リフレクションの受け手の型の解析（前向きの型の流れ＋後ろ向きの出どころ検索）
internal/reflecttrace reflect の計測と、実行時エラーメッセージの差し替え
internal/startup      init 完了の印と、起動時システムコールの記録・比較（strace）
internal/rtprune      runtime の削減（有効化できない機能のフックを定数化）
internal/testrun      go-treeshake test（テストバイナリでの検証）
testdata/apptests     go-treeshake test の検証用（テスト付きの小さなアプリ）
internal/plan         プランファイル（YAML）の読み書き
internal/binfmt       ELF/PE/Mach-O/wasm の読み込み、inittask、逆アセンブル、パッチ
internal/inittrace    GODEBUG=inittrace=1 の集計
testdata/             検証用プログラム
test/stdsweep/        標準ライブラリ blank import の網羅テストとレポート
scripts/verify.sh     linux で元バイナリと出力を比較
scripts/cross.sh      各ターゲットのサイズ比較と wasm 実行（Node.js）
```
