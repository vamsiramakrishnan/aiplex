use std::env;
use std::fs;
use std::process;

use aiplex_stateright::linearizability::verify_linearizability_jsonl;
use aiplex_stateright::provider_gate::GateModel;
use aiplex_stateright::quotaplex::{verify_trace_jsonl, QuotaModel};
use aiplex_stateright::quotaplex_loans::LoanBudgetModel;
use aiplex_stateright::routing_breaker::BreakerModel;
use stateright::{Checker, Model};

fn print_usage() {
    eprintln!(
        "Usage:\n  \
         aiplex-stateright check\n  \
         aiplex-stateright verify-trace <path-to-jsonl>\n  \
         aiplex-stateright verify-linearizability <history.jsonl>\n  \
         aiplex-stateright explore <quotaplex|loans|breaker|gate> [addr]"
    );
}

fn main() {
    let args: Vec<String> = env::args().collect();
    let Some(cmd) = args.get(1).map(String::as_str) else {
        print_usage();
        process::exit(2);
    };

    match cmd {
        "check" => {
            let q = QuotaModel.checker().spawn_bfs().join();
            q.assert_properties();
            println!(
                "quotaplex: {} unique states verified",
                q.unique_state_count()
            );

            let l = LoanBudgetModel.checker().spawn_bfs().join();
            l.assert_properties();
            println!(
                "quotaplex_loans: {} unique states verified",
                l.unique_state_count()
            );

            let b = BreakerModel::fixed().checker().spawn_bfs().join();
            b.assert_properties();
            println!(
                "routing_breaker: {} unique states verified",
                b.unique_state_count()
            );

            let g = GateModel::fixed().checker().spawn_bfs().join();
            g.assert_properties();
            println!(
                "provider_gate: {} unique states verified",
                g.unique_state_count()
            );
        }
        "verify-trace" => {
            let Some(path) = args.get(2) else {
                print_usage();
                process::exit(2);
            };
            let content = fs::read_to_string(path).unwrap_or_else(|e| {
                eprintln!("failed to read {path}: {e}");
                process::exit(1);
            });
            match verify_trace_jsonl(&content) {
                Ok(n) => println!("verified {n} trace steps from {path}"),
                Err(e) => {
                    eprintln!("trace conformance failure: {e}");
                    process::exit(1);
                }
            }
        }
        "verify-linearizability" => {
            let Some(path) = args.get(2) else {
                print_usage();
                process::exit(2);
            };
            let content = fs::read_to_string(path).unwrap_or_else(|e| {
                eprintln!("failed to read {path}: {e}");
                process::exit(1);
            });
            match verify_linearizability_jsonl(&content) {
                Ok(report) => println!("{report} from {path}"),
                Err(e) => {
                    eprintln!("linearizability failure: {e}");
                    process::exit(1);
                }
            }
        }
        "explore" => {
            let target = args.get(2).map(String::as_str).unwrap_or("quotaplex");
            let addr = args.get(3).map(String::as_str).unwrap_or("127.0.0.1:3000");
            println!("Serving Stateright Explorer for {target} at http://{addr}");
            match target {
                "quotaplex" => {
                    let _ = QuotaModel.checker().serve(addr);
                }
                "loans" | "quotaplex_loans" => {
                    let _ = LoanBudgetModel.checker().serve(addr);
                }
                "breaker" => {
                    let _ = BreakerModel::fixed().checker().serve(addr);
                }
                "gate" => {
                    let _ = GateModel::fixed().checker().serve(addr);
                }
                other => {
                    eprintln!("unknown model {other}");
                    process::exit(2);
                }
            }
        }
        _ => {
            print_usage();
            process::exit(2);
        }
    }
}
